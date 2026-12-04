package main

// device.go —— 通过 hdc 把输入注入模拟器。
//
// 用 uinput 的触摸/键盘接口：
//   uinput -T -d x y     按下
//   uinput -T -m x0 y0 x1 y1 keep smooth
//   uinput -T -u x y     抬起
//   uinput -K -d n / -u n 按键
//
// 设备命令每次单独 fork 一个 hdc 进程执行，顺序天然串行。
// 长驻 `hdc shell` 的方案已验证不可行，见 send 的注释。

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// 拖动速度上限（设备像素/秒）。
//
// 松手时系统会根据手势速度决定是否“甩”出去。实测（连续 5 步、每步 40px、
// 总拖拽 200px）：
//
//	250 px/s → 实际滚 200px（1.00 倍，正好跟手）
//	500 px/s → 实际滚 330px（1.65 倍，还是滑过头）
//	125 px/s → 实际滚  90px（0.45 倍，太慢反而滚不到位）
//
// 既不能快也不能太慢，250 是甜点。实现上不是给固定平滑时长，而是按距离
// 反推：小距离自动很短（跟手），大跳才拉长，速度恒在阈值附近。
const defaultDragSpeed = 250

// defaultMoveSmoothMS 是没给速度时的平滑时长兼最小响应。
// 注意 0 会让设备端完全不产生移动事件（表现为“按住拖不动”）。
const defaultMoveSmoothMS = 40

// maxMoveSmoothMS 限制单次平滑时长，避免大跳时卡住太久。
const maxMoveSmoothMS = 600

// defaultScrollStep 是滚轮每格滚动量的默认值：屏高 / 该值。
// 值越大滚得越少。早先写死 16，实测偏快，改到 32。
const defaultScrollStep = 32

// Device 是模拟器的一条输入通道。
type Device struct {
	Port    int
	RealW   int
	RealH   int
	HDCPath string
	Log     io.Writer // 调试输出；nil 表示不打
	DryRun  bool
	// DragSpeed 是拖动时允许的最大手指速度（设备像素/秒），见 defaultDragSpeed。
	DragSpeed int
	lastX     int
	lastY     int
	mu        sync.Mutex

	// 拖动是“最新位置覆盖”而不是排队：鼠标一抖就是几十个 move 事件，
	// 每个都 fork 一个 hdc（几十毫秒），排起队来松手后还在回放。
	moveMu     sync.Mutex
	pendingX   int
	pendingY   int
	hasPending bool
	moveBusy   bool

	// 滚轮同样是"累积合并"：转两下不能排两个完整滑动，否则松手后还在滚。
	scrollMu      sync.Mutex
	scrollX       int
	scrollY       int
	pendingScroll int
	scrollBusy    bool
}

// NewDevice 探测 hdc 路径与真机分辨率。
func NewDevice(port int) (*Device, error) {
	hdc, err := findHDC()
	if err != nil {
		return nil, err
	}
	d := &Device{Port: port, HDCPath: hdc, DragSpeed: defaultDragSpeed}
	if err := d.probeResolution(); err != nil {
		// 分辨率探测失败不致命，退化为按流分辨率下发
		fmt.Fprintf(os.Stderr, "警告：探测真机分辨率失败（%v），按流分辨率下发坐标\n", err)
		d.RealW, d.RealH = 0, 0
	}
	return d, nil
}

func findHDC() (string, error) {
	if p, err := exec.LookPath("hdc"); err == nil {
		return p, nil
	}
	// 常见的 DevEco / command-line-tools 安装位置（用 $HOME 拼接，不写死用户名）
	home, _ := os.UserHomeDir()
	candidates := []string{
		home + "/command-line-tools/sdk/default/openharmony/toolchains/hdc",
		"/Applications/DevEco-Studio.app/Contents/sdk/default/openharmony/toolchains/hdc",
	}
	for _, c := range candidates {
		if st, err := os.Stat(c); err == nil && !st.IsDir() {
			return c, nil
		}
	}
	// 在 DevEco 目录里兜底搜一把
	matches, _ := filepath.Glob("/Applications/DevEco-Studio.app/Contents/**/toolchains/hdc")
	if len(matches) > 0 {
		return matches[0], nil
	}
	return "", fmt.Errorf("找不到 hdc，请把 DevEco 的 toolchains 目录加进 PATH")
}

var resRe = regexp.MustCompile(`render resolution=(\d+)x(\d+)`)

func (d *Device) probeResolution() error {
	out, err := d.hdcOnce("hidumper -s RenderService -a screen")
	if err != nil {
		return err
	}
	m := resRe.FindStringSubmatch(out)
	if m == nil {
		return fmt.Errorf("hidumper 输出里没有分辨率")
	}
	d.RealW, _ = strconv.Atoi(m[1])
	d.RealH, _ = strconv.Atoi(m[2])
	return nil
}

// hdcOnce 跑一条一次性 hdc 命令。
func (d *Device) hdcOnce(shellCmd string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), hdcTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, d.HDCPath, "-t", fmt.Sprintf("127.0.0.1:%d", d.Port), "shell", shellCmd)
	cmd.WaitDelay = 2 * time.Second
	out, err := cmd.CombinedOutput()
	if err != nil && len(out) == 0 {
		return "", err
	}
	return string(out), nil
}

// send 把一条设备命令交给设备执行。
//
// 早先想用长驻 `hdc shell` 逐行喂命令，实测行不通：hdc 会报
// "Not support stdio TTY mode" 然后 "Command aborted"，stdin 里的命令
// 全被吞掉。所以这里老老实实每条命令 fork 一次 hdc。代价是每次多几十
// 毫秒，但触摸手势的顺序天然由串行执行保证，反而更稳。
func (d *Device) send(cmdline string) error {
	if d.DryRun {
		if d.Log != nil {
			fmt.Fprintf(d.Log, "[dry] %s\n", redactCommand(cmdline))
		}
		return nil
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	// 一定要带 context：WaitDelay 对"还没退出又没有 context"的进程不设任何
	// 期限，hdc 一卡住就会长时间占着 mu，输入和退出跟着一起挂起。
	ctx, cancel := context.WithTimeout(context.Background(), hdcTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, d.HDCPath, "-t", fmt.Sprintf("127.0.0.1:%d", d.Port), "shell", cmdline)
	cmd.WaitDelay = 2 * time.Second
	out, err := cmd.CombinedOutput()
	if d.Log != nil {
		fmt.Fprintf(d.Log, "[hdc] %s -> %s", redactCommand(cmdline), strings.TrimSpace(string(out)))
		if err != nil {
			fmt.Fprintf(d.Log, " (%v)", err)
		}
		fmt.Fprintln(d.Log)
	}
	return err
}

func redactCommand(cmdline string) string {
	if strings.HasPrefix(cmdline, "uinput -K -t '") {
		return fmt.Sprintf("uinput -K -t <%d 字>", utf8.RuneCountInString(unquoteShell(cmdline[len("uinput -K -t "):])))
	}
	if strings.HasPrefix(cmdline, "uitest uiInput text '") {
		return fmt.Sprintf("uitest uiInput text <%d 字>", utf8.RuneCountInString(unquoteShell(cmdline[len("uitest uiInput text "):])))
	}
	return cmdline
}

func unquoteShell(s string) string {
	if len(s) >= 2 && s[0] == '\'' && s[len(s)-1] == '\'' {
		return strings.ReplaceAll(s[1:len(s)-1], `'\''`, "'")
	}
	return s
}

// 这里的坐标全部是**设备坐标**：流分辨率 → 真机分辨率的换算由 mirror
// 用不可变快照统一完成，Device 不再持有可变的 StreamW/StreamH。
// 早先两边各存一份比例，事件可能用旧几何做命中、用新比例换算，坐标就飘了。

// TouchDown 按下。
func (d *Device) TouchDown(rx, ry int) error {
	if err := d.send(fmt.Sprintf("uinput -T -d %d %d", rx, ry)); err != nil {
		return err
	}
	d.setLast(rx, ry)
	return nil
}

// TouchMove 拖动到新位置。
//
// 只记"最新目标"，由后台协程逐个消化：同一时刻最多只有一个 hdc -m 在飞，
// 中间位置直接丢掉（移动端也是这样合并触摸事件的）。
func (d *Device) TouchMove(rx, ry int) {
	d.moveMu.Lock()
	d.pendingX, d.pendingY = rx, ry
	d.hasPending = true
	start := !d.moveBusy
	if start {
		d.moveBusy = true
	}
	d.moveMu.Unlock()
	if start {
		go d.moveLoop()
	}
}

func (d *Device) moveLoop() {
	for {
		d.moveMu.Lock()
		if !d.hasPending {
			d.moveBusy = false
			d.moveMu.Unlock()
			return
		}
		tx, ty := d.pendingX, d.pendingY
		d.hasPending = false
		fromX, fromY := d.lastX, d.lastY
		d.moveMu.Unlock()

		if tx == fromX && ty == fromY {
			continue
		}
		// 平滑时长按距离反推，把手指速度压在 DragSpeed 以下：给固定的
		// 小时长会让速度过快，松手被判为"甩"，内容会多滑一倍；给固定
		// 大时长又会让小距离也发蔫。注意不能给 0，设备端会完全不移动。
		dx, dy := tx-fromX, ty-fromY
		if dx < 0 {
			dx = -dx
		}
		if dy < 0 {
			dy = -dy
		}
		if dist := max(dx, dy); dist > 0 {
			smooth := d.moveSmoothFor(dist)
			if err := d.send(fmt.Sprintf("uinput -T -m %d %d %d %d %d", fromX, fromY, tx, ty, smooth)); err == nil {
				d.setLast(tx, ty)
			}
		}
	}
}

// moveSmoothFor 按距离算出平滑时长，使手指速度不超过 DragSpeed。
//
// 小距离自动很短（跟手），大跳才拉长，整体速度恒在惯性阈值以下。
func (d *Device) moveSmoothFor(dist int) int {
	if d.DragSpeed <= 0 {
		return defaultMoveSmoothMS
	}
	return min(max(dist*1000/d.DragSpeed, 8), maxMoveSmoothMS)
}

// waitMoves 等后台的移动命令都发完，保证抬手不会插到移动前面。
func (d *Device) waitMoves() {
	for {
		d.moveMu.Lock()
		busy := d.moveBusy || d.hasPending
		d.moveMu.Unlock()
		if !busy {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// TouchUp 抬起（设备坐标）。
func (d *Device) TouchUp(rx, ry int) error {
	d.waitMoves()
	if err := d.send(fmt.Sprintf("uinput -T -u %d %d", rx, ry)); err != nil {
		return err
	}
	d.setLast(rx, ry)
	return nil
}

// setLast 统一在 moveMu 下写 lastX/lastY。
// 之前 TouchDown/TouchUp 在锁外写，moveLoop 在 moveMu 里读写，是数据竞争。
func (d *Device) setLast(rx, ry int) {
	d.moveMu.Lock()
	d.lastX, d.lastY = rx, ry
	d.moveMu.Unlock()
}

// LastTouch 返回最后一次确认的设备坐标。
func (d *Device) LastTouch() (int, int) {
	d.moveMu.Lock()
	defer d.moveMu.Unlock()
	return d.lastX, d.lastY
}

const (
	// maxScrollAccum 限制一次最多累积多少设备像素的滚动，防止攒出十几次拖拽。
	maxScrollAccum = 700
	// -g 的按下时间下限，规范要求 >= 500ms，总时长至少是它的两倍。
	minPressMS = 500
	// 单次拖拽的总时长上限，再长就太迟钝了。
	maxDragTotalMS = 1500
)

// Scroll 累积滚轮滚动量，由后台协程串行消化。
//
// 早先是"一格滚轮 = 一次完整滑动"，一次滑动要发 d/m/u 三条 hdc（约 450ms）。
// 滚轮转两下就排两个滑动，松手后画面还在滚，而且每格距离还是 1/6 屏高，太远。
func (d *Device) Scroll(rx, ry, dy int) {
	d.scrollMu.Lock()
	d.scrollX, d.scrollY = rx, ry
	d.pendingScroll += dy
	if d.pendingScroll > maxScrollAccum {
		d.pendingScroll = maxScrollAccum
	}
	if d.pendingScroll < -maxScrollAccum {
		d.pendingScroll = -maxScrollAccum
	}
	start := !d.scrollBusy
	if start {
		d.scrollBusy = true
	}
	d.scrollMu.Unlock()
	if start {
		go d.scrollLoop()
	}
}

func (d *Device) scrollLoop() {
	for {
		d.scrollMu.Lock()
		if d.pendingScroll == 0 {
			d.scrollBusy = false
			d.scrollMu.Unlock()
			return
		}
		dy := d.pendingScroll
		d.pendingScroll = 0
		x, y := d.scrollX, d.scrollY
		d.scrollMu.Unlock()

		d.swipeOnce(x, y, dy)
	}
}

// swipeOnce 用 -g 做一次完整拖拽。
//
// 为什么不用 d/m/u：那样松手时的手势速度很高，系统会当成"甩"，加上惯性后
// 实际滚动量是拖拽距离的 2.4 倍（实测拖 172px 滚了 410px），完全不可控。
// 试过末尾停顿、加长平滑时间、拆成多段小移动，都压不住惯性。
//
// -g 的 pressTime 最短 500ms、totalTime 至少 2×pressTime，所以一次至少 1 秒，
// 但实测滚动量 ≈ 拖拽距离（172px 拖 → 160px 滚，0.93 倍），可以按格精确控制。
func (d *Device) swipeOnce(x, y, dy int) {
	if dy == 0 {
		return
	}
	d.waitMoves()

	dist := dy
	if dist < 0 {
		dist = -dist
	}
	// 保持速度在 500px/s 以内，避免又滑出惯性
	total := max(2*minPressMS, dist*2)
	total = min(total, maxDragTotalMS)

	if err := d.send(fmt.Sprintf("uinput -T -g %d %d %d %d %d %d", x, y, x, y+dy, minPressMS, total)); err == nil {
		d.setLast(x, y+dy)
	}
}

// Key 按下并释放一个按键。
func (d *Device) Key(code int) error {
	return d.send(fmt.Sprintf("uinput -K -d %d -u %d", code, code))
}

// Text 把一段文字送进模拟器。
//
// 两条通道，按字符类型分流，顺序严格保持：
//   - ASCII 走 `uinput -K -t`，快（约 80ms），一次可以送一整段
//   - 非 ASCII 走 `uitest uiInput text`，慢（约 950ms），但它是无障碍/剪贴板
//     通道，能吃中文和表情；代价是只能打进"当前已聚焦"的输入框
//
// 早先以为中文没法输入，是只试了 uinput 和模拟器的 -fill（两者都明确只支持
// ASCII）；uitest 这条路是后来才找到的。
func (d *Device) Text(s string) {
	for _, cmd := range textCommands(s) {
		_ = d.send(cmd)
	}
}

// textCommands 把一段文字拆成若干条设备命令，严格保持原有顺序。
//
// ASCII 走 `uinput -K -t`（约 80ms），非 ASCII 走 `uitest uiInput text`
// （约 950ms，但能吃中文和表情）。两者交替出现时会切分成多条，顺序不能乱。
func textCommands(s string) []string {
	const maxASCII = 128
	const maxWide = 300

	var out []string
	var ascii, wide strings.Builder

	flushASCII := func() {
		for ascii.Len() > 0 {
			n := min(ascii.Len(), maxASCII)
			out = append(out, "uinput -K -t "+shellQuote(ascii.String()[:n]))
			rest := ascii.String()[n:]
			ascii.Reset()
			ascii.WriteString(rest)
		}
	}
	flushWide := func() {
		str := wide.String()
		wide.Reset()
		for len(str) > 0 {
			n := min(len(str), maxWide)
			// 别把多字节字符切成两半
			for n < len(str) && !utf8.RuneStart(str[n]) {
				n--
			}
			out = append(out, "uitest uiInput text "+shellQuote(str[:n]))
			str = str[n:]
		}
	}

	for _, r := range s {
		if r >= 0x20 && r < 0x7f {
			flushWide()
			ascii.WriteRune(r)
			continue
		}
		flushASCII()
		wide.WriteRune(r)
	}
	flushASCII()
	flushWide()
	return out
}

// shellQuote 把字符串包成设备 shell 里安全的单引号字面量。
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// Close 释放资源。现在没有长驻进程了，留个口子方便以后加。
func (d *Device) Close() {}
