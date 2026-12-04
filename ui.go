//go:build darwin

package main

// ui.go —— 给 agent 用的三个子命令：截图、控件树、按控件操作。
//
// 镜像模式是给人看的；agent 更适合"一条命令进去、一条结果出来"。
// 有了这三个，agent 就不用靠肉眼猜坐标，而是按控件 id / 文本定位：
//
//	rex-ohos shot              → 存一张图，打印路径
//	rex-ohos ui                → 打印可操作的控件树（含中心坐标）
//	rex-ohos click --id xxx    → 点控件中心
//	rex-ohos click --text 登录  → 按文本定位再点
//
// 底层是设备自带的 snapshot_display 和 uitest dumpLayout。

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// hdcTimeout 是单条设备命令的执行上限。
//
// exec.Cmd.WaitDelay 只对"已经有 context 或进程已退出"的情况生效，
// 对无 context 且卡住的子进程完全不设期限——hdc 卡住时输入和退出会一起挂起。
const hdcTimeout = 15 * time.Second

// uniqueDevicePath 生成一次性的设备端路径。
//
// 早先截图和控件树用固定文件名，两个并发请求（或多台设备）会互相覆盖，
// 甚至读到上一次的结果。
func uniqueDevicePath(prefix, ext string) string {
	return fmt.Sprintf("/data/local/tmp/rex-ohos-%s-%d-%d%s", prefix, os.Getpid(), time.Now().UnixNano(), ext)
}

// --- hdc 基础封装 ---

func hdcAddr(port int) string { return fmt.Sprintf("127.0.0.1:%d", port) }

// hdcRun 在设备上跑一条 shell 命令。
func hdcRun(port int, shellCmd string) (string, error) {
	hdc, err := findHDC()
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(context.Background(), hdcTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, hdc, "-t", hdcAddr(port), "shell", shellCmd)
	cmd.WaitDelay = 2 * time.Second
	out, err := cmd.CombinedOutput()
	if err != nil && len(out) == 0 {
		return "", err
	}
	return string(out), nil
}

// hdcRecv 把设备上的文件取回本地。
func hdcRecv(port int, remote, local string) error {
	hdc, err := findHDC()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), hdcTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, hdc, "-t", hdcAddr(port), "file", "recv", remote, local)
	cmd.WaitDelay = 2 * time.Second
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("取回 %s 失败：%v（%s）", remote, err, strings.TrimSpace(string(out)))
	}
	return nil
}

// valueFlags 列出"需要紧跟一个值"的开关，供 splitArgs 识别。
var valueFlags = map[string]bool{
	"-port": true, "--port": true,
	"-id": true, "--id": true,
	"-text": true, "--text": true,
	"-o": true, "--o": true,
	"-d": true, "--d": true,
	"-t": true, "--t": true,
	"-a": true, "--a": true,
	"-timeout": true, "--timeout": true,
}

// splitArgs 把开关和位置参数分开。
//
// Go 的 flag 包遇到第一个位置参数就停止解析，所以 `click 628 1500 --dry-run`
// 里的 --dry-run 会被当成位置参数、静默失效。这里先拆一遍，位置参数写哪儿都行。
func splitArgs(args []string) (flags, pos []string) {
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			// 标准分隔符：后面全部当字面量（比如 text -- -hello）
			pos = append(pos, args[i+1:]...)
			return
		}
		if !strings.HasPrefix(a, "-") || a == "-" {
			pos = append(pos, a)
			continue
		}
		flags = append(flags, a)
		if _, _, hasValue := strings.Cut(a, "="); hasValue {
			continue
		}
		if valueFlags[a] && i+1 < len(args) {
			flags = append(flags, args[i+1])
			i++
		}
	}
	return flags, pos
}

// resolveDevicePort 决定子命令要操作哪个设备。
func resolveDevicePort(given int) (int, error) {
	if given > 0 {
		return given, nil
	}
	if p := portFromHDC(); p > 0 {
		return p, nil
	}
	return 0, fmt.Errorf("没有找到已连接的模拟器；用 -port 指定端口，或先 rex-ohos up")
}

// --- 截图 ---

// cmdShot 截一张图存到本地，打印绝对路径（方便 agent 直接读）。
func cmdShot(args []string) int {
	fs := flag.NewFlagSet("shot", flag.ExitOnError)
	port := fs.Int("port", 0, "模拟器 hdc 端口")
	out := fs.String("o", "", "输出文件路径（默认临时目录下的时间戳 jpeg）")
	_ = fs.Parse(args)

	p, err := resolveDevicePort(*port)
	if err != nil {
		fmt.Fprintf(os.Stderr, "❌ %v\n", err)
		return 1
	}

	target := *out
	if target == "" {
		target = filepath.Join(os.TempDir(), fmt.Sprintf("rex-ohos-%d.jpeg", time.Now().UnixNano()))
	}
	abs, err := filepath.Abs(target)
	if err != nil {
		abs = target
	}

	remote := uniqueDevicePath("shot", ".jpeg")
	defer hdcRun(p, "rm -f "+remote) // 尽力清理，失败无所谓

	if outStr, err := hdcRun(p, "snapshot_display -f "+remote); err != nil {
		fmt.Fprintf(os.Stderr, "❌ 设备截图失败：%v（%s）\n", err, strings.TrimSpace(outStr))
		return 1
	}
	if err := hdcRecv(p, remote, abs); err != nil {
		fmt.Fprintf(os.Stderr, "❌ %v\n", err)
		return 1
	}
	// 只检查传输调用成功是不够的，确认文件真的落地且有内容
	if st, err := os.Stat(abs); err != nil || st.Size() == 0 {
		fmt.Fprintf(os.Stderr, "❌ 截图文件没有生成：%s\n", abs)
		return 1
	}
	fmt.Println(abs)
	return 0
}

// --- 控件树 ---

// uiAttr 是 dumpLayout 里每个节点的属性。
// 注意 clickable/enabled/focused 都是字符串 "true"/"false"，不是布尔。
type uiAttr struct {
	Type       string `json:"type"`
	ID         string `json:"id"`
	Text       string `json:"text"`
	Bounds     string `json:"bounds"`
	Clickable  string `json:"clickable"`
	Enabled    string `json:"enabled"`
	Focused    string `json:"focused"`
	BundleName string `json:"bundleName"`
}

type uiNode struct {
	Attr     uiAttr   `json:"attributes"`
	Children []uiNode `json:"children"`
}

var boundsRe = regexp.MustCompile(`^\[(-?\d+),(-?\d+)\]\[(-?\d+),(-?\d+)\]$`)

// rect 是控件在设备坐标系里的矩形。
type rect struct{ X1, Y1, X2, Y2 int }

func (r rect) valid() bool        { return r.X2 > r.X1 && r.Y2 > r.Y1 }
func (r rect) center() (int, int) { return (r.X1 + r.X2) / 2, (r.Y1 + r.Y2) / 2 }
func (r rect) String() string {
	return fmt.Sprintf("[%d,%d][%d,%d]", r.X1, r.Y1, r.X2, r.Y2)
}

func parseRect(s string) (rect, bool) {
	m := boundsRe.FindStringSubmatch(strings.TrimSpace(s))
	if m == nil {
		return rect{}, false
	}
	n := make([]int, 4)
	for i := 0; i < 4; i++ {
		v, err := strconv.Atoi(m[i+1])
		if err != nil {
			return rect{}, false
		}
		n[i] = v
	}
	return rect{n[0], n[1], n[2], n[3]}, true
}

// interesting 判断一个节点是否值得展示／可操作。
func (n uiNode) interesting() bool {
	return n.Attr.ID != "" || n.Attr.Text != "" || n.Attr.Clickable == "true"
}

// fetchLayout 取回控件树。
func fetchLayout(port int) ([]byte, error) {
	remote := uniqueDevicePath("ui", ".json")
	defer hdcRun(port, "rm -f "+remote)

	if out, err := hdcRun(port, "uitest dumpLayout -p "+remote); err != nil {
		return nil, fmt.Errorf("dumpLayout 失败：%v（%s）", err, strings.TrimSpace(out))
	}

	f, err := os.CreateTemp("", "rex-ohos-ui-*.json")
	if err != nil {
		return nil, err
	}
	local := f.Name()
	f.Close()
	defer os.Remove(local)

	if err := hdcRecv(port, remote, local); err != nil {
		return nil, err
	}
	data, err := os.ReadFile(local)
	if err != nil {
		return nil, err
	}
	if len(data) == 0 {
		return nil, fmt.Errorf("控件树为空（dumpLayout 可能失败）")
	}
	return data, nil
}

// cmdUI 打印控件树。
func cmdUI(args []string) int {
	fs := flag.NewFlagSet("ui", flag.ExitOnError)
	port := fs.Int("port", 0, "模拟器 hdc 端口")
	all := fs.Bool("all", false, "显示全部节点（默认只看有 id/文本/可点击的）")
	raw := fs.Bool("json", false, "输出原始 JSON")
	_ = fs.Parse(args)

	p, err := resolveDevicePort(*port)
	if err != nil {
		fmt.Fprintf(os.Stderr, "❌ %v\n", err)
		return 1
	}
	data, err := fetchLayout(p)
	if err != nil {
		fmt.Fprintf(os.Stderr, "❌ %v\n", err)
		return 1
	}
	if *raw {
		os.Stdout.Write(data)
		fmt.Println()
		return 0
	}
	var root uiNode
	if err := json.Unmarshal(data, &root); err != nil {
		fmt.Fprintf(os.Stderr, "❌ 解析控件树失败：%v\n", err)
		return 1
	}
	fmt.Printf("# %s  %s\n", escapeCtl(root.Attr.BundleName), time.Now().Format("15:04:05"))
	printTree(&root, 0, *all)
	return 0
}

// printTree 递归打印。缩进反映层级，右侧给出中心点方便直接点。
func printTree(n *uiNode, depth int, all bool) {
	if all || n.interesting() {
		r, ok := parseRect(n.Attr.Bounds)
		pad := strings.Repeat("  ", depth)
		line := fmt.Sprintf("%s%s", pad, escapeCtl(n.Attr.Type))
		if n.Attr.ID != "" {
			line += " #" + escapeCtl(n.Attr.ID)
		}
		if n.Attr.Text != "" {
			line += " \"" + escapeCtl(n.Attr.Text) + "\""
		}
		if ok && r.valid() {
			cx, cy := r.center()
			line += fmt.Sprintf("  @%d,%d  %s", cx, cy, r)
		}
		if n.Attr.Clickable == "true" {
			line += "  [可点]"
		}
		if n.Attr.Focused == "true" {
			line += "  [焦点]"
		}
		fmt.Println(line)
	}
	for i := range n.Children {
		printTree(&n.Children[i], depth+1, all)
	}
}

// escapeCtl 防止设备返回的控制字符伪造终端输出；有效 UTF-8 可打印字符保留。
func escapeCtl(s string) string {
	var b strings.Builder
	for len(s) > 0 {
		r, size := utf8.DecodeRuneInString(s)
		if r == utf8.RuneError && size == 1 {
			fmt.Fprintf(&b, "\\x%02X", s[0])
			s = s[1:]
			continue
		}
		s = s[size:]
		if r <= 0x1f || (r >= 0x7f && r <= 0x9f) {
			if r <= 0xff {
				fmt.Fprintf(&b, "\\x%02X", r)
			} else {
				fmt.Fprintf(&b, "\\u%04X", r)
			}
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

// findNodes 按 id 精确匹配或按文本包含匹配，返回所有命中节点。
func findNodes(n *uiNode, id, text string) []*uiNode {
	var out []*uiNode
	var walk func(*uiNode)
	walk = func(cur *uiNode) {
		match := false
		if id != "" && cur.Attr.ID == id {
			match = true
		}
		if text != "" && cur.Attr.Text != "" && strings.Contains(cur.Attr.Text, text) {
			match = true
		}
		if match {
			out = append(out, cur)
		}
		for i := range cur.Children {
			walk(&cur.Children[i])
		}
	}
	walk(n)
	return out
}

// --- 点击 ---

// cmdClick 点一个控件或一个坐标。
func cmdClick(args []string) int {
	fs := flag.NewFlagSet("click", flag.ExitOnError)
	port := fs.Int("port", 0, "模拟器 hdc 端口")
	id := fs.String("id", "", "控件 id（精确匹配）")
	text := fs.String("text", "", "控件文本（包含匹配）")
	long := fs.Bool("long", false, "长按（默认 1000ms）")
	dbl := fs.Bool("double", false, "双击")
	dry := fs.Bool("dry-run", false, "只打印坐标，不真的点")
	flags, pos := splitArgs(args)
	_ = fs.Parse(flags)

	p, err := resolveDevicePort(*port)
	if err != nil {
		fmt.Fprintf(os.Stderr, "❌ %v\n", err)
		return 1
	}

	var x, y int
	switch {
	case *id != "" || *text != "":
		data, err := fetchLayout(p)
		if err != nil {
			fmt.Fprintf(os.Stderr, "❌ %v\n", err)
			return 1
		}
		var root uiNode
		if err := json.Unmarshal(data, &root); err != nil {
			fmt.Fprintf(os.Stderr, "❌ 解析控件树失败：%v\n", err)
			return 1
		}
		hits := findNodes(&root, *id, *text)
		if len(hits) == 0 {
			fmt.Fprintf(os.Stderr, "❌ 没找到匹配的控件（id=%q text=%q）\n", escapeCtl(*id), escapeCtl(*text))
			return 1
		}
		// 优先取"可点击"的节点：按文本匹配很容易同时命中父容器和按钮，
		// 直接取第一个会点到容器上（容器点了没反应）。
		var picked, fallback *uiNode
		for _, h := range hits {
			r, ok := parseRect(h.Attr.Bounds)
			if !ok || !r.valid() {
				continue
			}
			if fallback == nil {
				fallback = h
			}
			if h.Attr.Clickable == "true" {
				picked = h
				break
			}
		}
		if picked == nil {
			picked = fallback
		}
		if picked == nil {
			fmt.Fprintf(os.Stderr, "❌ 匹配到 %d 个控件，但都没有有效坐标\n", len(hits))
			return 1
		}
		r, _ := parseRect(picked.Attr.Bounds)
		x, y = r.center()
		fmt.Fprintf(os.Stderr, "→ %s #%s \"%s\" 中心 (%d,%d)\n",
			escapeCtl(picked.Attr.Type), escapeCtl(picked.Attr.ID), escapeCtl(picked.Attr.Text), x, y)
	default:
		if len(pos) < 2 {
			fmt.Fprintln(os.Stderr, "用法：rex-ohos click --id <控件id> | --text <文本> | <x> <y>")
			return 1
		}
		x, errX := strconv.Atoi(pos[0])
		y, errY := strconv.Atoi(pos[1])
		if errX != nil || errY != nil {
			fmt.Fprintf(os.Stderr, "❌ 坐标不是整数：%q %q\n", pos[0], pos[1])
			return 1
		}
		if x < 0 || y < 0 {
			fmt.Fprintf(os.Stderr, "❌ 坐标不能为负：(%d,%d)\n", x, y)
			return 1
		}
	}

	var cmd string
	switch {
	case *long:
		cmd = fmt.Sprintf("uinput -T -d %d %d -i 1000 -u %d %d", x, y, x, y)
	case *dbl:
		cmd = fmt.Sprintf("uinput -T -c %d %d 100 -c %d %d", x, y, x, y)
	default:
		cmd = fmt.Sprintf("uinput -T -c %d %d", x, y)
	}

	if *dry {
		fmt.Println(cmd)
		return 0
	}
	if out, err := hdcRun(p, cmd); err != nil {
		fmt.Fprintf(os.Stderr, "❌ 注入失败：%v（%s）\n", err, strings.TrimSpace(out))
		return 1
	}
	return 0
}

// --- 文字 ---

// cmdText 把一段文字送进当前聚焦的输入框（ASCII 和中文都行）。
func cmdText(args []string) int {
	fs := flag.NewFlagSet("text", flag.ExitOnError)
	port := fs.Int("port", 0, "模拟器 hdc 端口")
	dry := fs.Bool("dry-run", false, "只打印命令，不真的输入")
	flags, pos := splitArgs(args)
	_ = fs.Parse(flags)

	s := strings.Join(pos, " ")
	if s == "" {
		fmt.Fprintln(os.Stderr, "用法：rex-ohos text <文字>")
		return 1
	}
	p, err := resolveDevicePort(*port)
	if err != nil {
		fmt.Fprintf(os.Stderr, "❌ %v\n", err)
		return 1
	}
	for _, cmd := range textCommands(s) {
		if *dry {
			fmt.Println(cmd)
			continue
		}
		if out, err := hdcRun(p, cmd); err != nil {
			fmt.Fprintf(os.Stderr, "❌ 输入失败：%v（%s）\n", err, strings.TrimSpace(out))
			return 1
		}
	}
	return 0
}
