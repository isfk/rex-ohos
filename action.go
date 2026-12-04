//go:build darwin

package main

// action.go —— 脚本化动作：滑动、按键、拉起应用、等待界面。
//
// 配合 ui.go 的 shot / ui / click / text，agent 就能编排完整的 UI 验证流程：
//
//	rex-ohos launch com.ktkt.hmos.jys
//	rex-ohos wait --text 水平仪
//	rex-ohos click --text 开启
//	rex-ohos wait --text 相机已开 --timeout 5s
//	rex-ohos shot -o /tmp/after.jpeg
//
// wait 的意义在于精确同步：没有它，脚本只能 sleep 一个拍脑袋的秒数。

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// keyCodes 常用按键。数值取自鸿蒙的 oh_key_code.h。
var keyCodes = map[string]int{
	"back":        keyBack,
	"home":        keyHome,
	"power":       keyPower,
	"volume_up":   keyVolUp,
	"volume_down": keyVolDown,
	"enter":       keyEnter,
	"del":         keyDel,
	"delete":      keyDel,
	"tab":         keyTab,
	"space":       keySpace,
	"escape":      keyEscape,
	"menu":        keyMenu,
	"up":          keyUp,
	"down":        keyDown,
	"left":        keyLeft,
	"right":       keyRight,
}

var resRe2 = regexp.MustCompile(`render resolution=(\d+)x(\d+)`)

// deviceResolution 取设备当前分辨率。
func deviceResolution(port int) (w, h int, err error) {
	out, err := hdcRun(port, "hidumper -s RenderService -a screen")
	if err != nil {
		return 0, 0, fmt.Errorf("取分辨率失败：%v", err)
	}
	m := resRe2.FindStringSubmatch(out)
	if m == nil {
		return 0, 0, fmt.Errorf("hidumper 输出里没有分辨率")
	}
	w, _ = strconv.Atoi(m[1])
	h, _ = strconv.Atoi(m[2])
	return w, h, nil
}

// swipePoints 根据方向算出滑动起止点（纯函数，方便测试）。
//
// dist 是滑动距离；起点默认在中心，沿滑动反方向偏移一半，
// 这样整段滑动都落在屏幕内。
func swipePoints(w, h int, dir string, dist, cx, cy int) (x1, y1, x2, y2 int, err error) {
	if w <= 0 || h <= 0 {
		return 0, 0, 0, 0, fmt.Errorf("分辨率非法")
	}
	if dist <= 0 {
		return 0, 0, 0, 0, fmt.Errorf("距离必须为正")
	}
	half := dist / 2
	x1, y1, x2, y2 = cx, cy, cx, cy
	switch dir {
	case "up": // 手指上滑 → 内容向上翻
		y1, y2 = cy+half, cy-half
	case "down":
		y1, y2 = cy-half, cy+half
	case "left":
		x1, x2 = cx+half, cx-half
	case "right":
		x1, x2 = cx-half, cx+half
	default:
		return 0, 0, 0, 0, fmt.Errorf("方向只能是 up/down/left/right，收到 %q", dir)
	}
	if x1 < 0 || y1 < 0 || x2 < 0 || y2 < 0 || x1 >= w || x2 >= w || y1 >= h || y2 >= h {
		return 0, 0, 0, 0, fmt.Errorf("滑动超出屏幕范围：(%d,%d)→(%d,%d)，屏 %dx%d", x1, y1, x2, y2, w, h)
	}
	return x1, y1, x2, y2, nil
}

// cmdSwipe 做一次滑动。
func cmdSwipe(args []string) int {
	fs := flag.NewFlagSet("swipe", flag.ExitOnError)
	port := fs.Int("port", 0, "模拟器 hdc 端口")
	dist := fs.Int("d", 0, "滑动距离（设备像素），默认屏高的 1/3")
	total := fs.Int("t", 400, "滑动总时长（毫秒），最小 1000")
	dry := fs.Bool("dry-run", false, "只打印命令")
	flags, pos := splitArgs(args)
	_ = fs.Parse(flags)

	if len(pos) < 1 {
		fmt.Fprintln(os.Stderr, "用法：rex-ohos swipe <up|down|left|right> [-d 距离]")
		return 1
	}
	dir := pos[0]

	p, err := resolveDevicePort(*port)
	if err != nil {
		fmt.Fprintf(os.Stderr, "❌ %v\n", err)
		return 1
	}
	w, h, err := deviceResolution(p)
	if err != nil {
		fmt.Fprintf(os.Stderr, "❌ %v\n", err)
		return 1
	}

	d := *dist
	if d <= 0 {
		// 默认取滑动轴上的 1/3
		if dir == "up" || dir == "down" {
			d = h / 3
		} else {
			d = w / 3
		}
	}
	x1, y1, x2, y2, err := swipePoints(w, h, dir, d, w/2, h/2)
	if err != nil {
		fmt.Fprintf(os.Stderr, "❌ %v\n", err)
		return 1
	}

	// -g 的按下时间最少 500ms，总时长至少是它的两倍
	ms := max(*total, 2*minPressMS)
	cmd := fmt.Sprintf("uinput -T -g %d %d %d %d %d %d", x1, y1, x2, y2, minPressMS, ms)
	if *dry {
		fmt.Println(cmd)
		return 0
	}
	if out, err := hdcRun(p, cmd); err != nil {
		fmt.Fprintf(os.Stderr, "❌ 滑动失败：%v（%s）\n", err, strings.TrimSpace(out))
		return 1
	}
	return 0
}

// cmdKey 按一个键。
func cmdKey(args []string) int {
	fs := flag.NewFlagSet("key", flag.ExitOnError)
	port := fs.Int("port", 0, "模拟器 hdc 端口")
	dry := fs.Bool("dry-run", false, "只打印命令")
	flags, pos := splitArgs(args)
	_ = fs.Parse(flags)

	if len(pos) < 1 {
		names := make([]string, 0, len(keyCodes))
		for k := range keyCodes {
			names = append(names, k)
		}
		fmt.Fprintf(os.Stderr, "用法：rex-ohos key <名称>\n可用：%s\n", strings.Join(names, " "))
		return 1
	}
	name := strings.ToLower(pos[0])
	code, ok := keyCodes[name]
	if !ok {
		fmt.Fprintf(os.Stderr, "❌ 不认识的按键 %q\n", name)
		return 1
	}
	p, err := resolveDevicePort(*port)
	if err != nil {
		fmt.Fprintf(os.Stderr, "❌ %v\n", err)
		return 1
	}
	cmd := fmt.Sprintf("uinput -K -d %d -u %d", code, code)
	if *dry {
		fmt.Println(cmd)
		return 0
	}
	if out, err := hdcRun(p, cmd); err != nil {
		fmt.Fprintf(os.Stderr, "❌ 按键失败：%v（%s）\n", err, strings.TrimSpace(out))
		return 1
	}
	return 0
}

// cmdLaunch 按包名拉起应用。
func cmdLaunch(args []string) int {
	fs := flag.NewFlagSet("launch", flag.ExitOnError)
	port := fs.Int("port", 0, "模拟器 hdc 端口")
	ability := fs.String("a", "", "Ability 名（默认用包名推断，不行就留空让系统挑主入口）")
	dry := fs.Bool("dry-run", false, "只打印命令")
	flags, pos := splitArgs(args)
	_ = fs.Parse(flags)

	if len(pos) < 1 {
		fmt.Fprintln(os.Stderr, "用法：rex-ohos launch <bundleName> [-a AbilityName]")
		return 1
	}
	bundle := pos[0]
	p, err := resolveDevicePort(*port)
	if err != nil {
		fmt.Fprintf(os.Stderr, "❌ %v\n", err)
		return 1
	}

	cmd := "aa start -b " + shellQuote(bundle)
	if *ability != "" {
		cmd += " -a " + shellQuote(*ability)
	}
	if *dry {
		fmt.Println(cmd)
		return 0
	}
	out, err := hdcRun(p, cmd)
	if err != nil || strings.Contains(out, "error") {
		fmt.Fprintf(os.Stderr, "❌ 拉起失败：%s\n", strings.TrimSpace(out))
		return 1
	}
	return 0
}

// cmdWait 等界面上出现（或消失）某个控件。
func cmdWait(args []string) int {
	fs := flag.NewFlagSet("wait", flag.ExitOnError)
	port := fs.Int("port", 0, "模拟器 hdc 端口")
	id := fs.String("id", "", "等控件 id 出现")
	text := fs.String("text", "", "等控件文本出现")
	gone := fs.Bool("gone", false, "反过来：等它消失")
	timeout := fs.Duration("timeout", 10*time.Second, "超时时间")
	_ = fs.Parse(args)

	if *id == "" && *text == "" {
		fmt.Fprintln(os.Stderr, "用法：rex-ohos wait --text <文本> | --id <控件id> [--gone] [--timeout 10s]")
		return 1
	}
	p, err := resolveDevicePort(*port)
	if err != nil {
		fmt.Fprintf(os.Stderr, "❌ %v\n", err)
		return 1
	}

	if *timeout <= 0 {
		fmt.Fprintln(os.Stderr, "❌ --timeout 必须大于 0")
		return 1
	}

	start := time.Now()
	for {
		found, desc, perr := waitProbe(p, *id, *text)
		// 采样失败不算"控件消失"：继续等，直到超时
		if perr == nil && found != *gone { // gone=false 时要 found；gone=true 时要 !found
			fmt.Printf("✅ %.1fs 达成：%s\n", time.Since(start).Seconds(), desc)
			return 0
		}
		if time.Since(start) > *timeout {
			want := "出现"
			if *gone {
				want = "消失"
			}
			msg := ""
			if perr != nil {
				msg = fmt.Sprintf("；最后一次采样失败：%v", perr)
			}
			fmt.Fprintf(os.Stderr, "❌ 超时 %v，仍未等到控件%s（id=%q text=%q）%s\n",
				*timeout, want, escapeCtl(*id), escapeCtl(*text), msg)
			return 1
		}
		time.Sleep(300 * time.Millisecond)
	}
}

// waitProbe 抓一次控件树，判断目标是否存在。
//
// 采样失败必须单独用 error 表达，不能返回 found=false —— 否则
// `wait --gone` 会把"设备断开"当成"控件已消失"，直接假成功。
func waitProbe(port int, id, text string) (found bool, desc string, err error) {
	data, err := fetchLayout(port)
	if err != nil {
		return false, "", err
	}
	var root uiNode
	if err := json.Unmarshal(data, &root); err != nil {
		return false, "", fmt.Errorf("控件树解析失败：%w", err)
	}
	hits := findNodes(&root, id, text)
	if len(hits) == 0 {
		return false, "未出现", nil
	}
	n := hits[0]
	desc = escapeCtl(n.Attr.Type)
	if n.Attr.ID != "" {
		desc += " #" + escapeCtl(n.Attr.ID)
	}
	if n.Attr.Text != "" {
		desc += fmt.Sprintf(" %q", escapeCtl(n.Attr.Text))
	}
	return true, desc, nil
}
