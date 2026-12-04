//go:build darwin

package main

// rex-ohos —— 把 HarmonyOS 模拟器的画面与操作，塞进 Rex 的一个窗格。
//
// 思路：模拟器以 -streamOutput 把每一帧写进 POSIX 共享内存；本程序读出帧，
// 缩放后按 Kitty graphics protocol 画到当前终端窗格里；键盘鼠标事件则通过
// hdc + uinput 转发回模拟器。因为 Rex 的终端核心是 libghostty-vt，支持
// Kitty 图形协议，所以窗格里可以真的显示出画面，而不是字符画。

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unicode/utf8"
)

const version = "0.1.0"

func main() {
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "up":
			os.Exit(cmdUp(os.Args[2:]))
		case "doctor":
			os.Exit(cmdDoctor())
		case "testkitty":
			os.Exit(cmdTestKitty(os.Args[2:]))
		case "shot":
			os.Exit(cmdShot(os.Args[2:]))
		case "ui":
			os.Exit(cmdUI(os.Args[2:]))
		case "click":
			os.Exit(cmdClick(os.Args[2:]))
		case "text":
			os.Exit(cmdText(os.Args[2:]))
		case "swipe":
			os.Exit(cmdSwipe(os.Args[2:]))
		case "key":
			os.Exit(cmdKey(os.Args[2:]))
		case "launch":
			os.Exit(cmdLaunch(os.Args[2:]))
		case "wait":
			os.Exit(cmdWait(os.Args[2:]))
		case "version", "-v", "--version":
			fmt.Printf("rex-ohos %s\n", version)
			return
		}
	}
	os.Exit(cmdMirror(os.Args[1:]))
}

// options 是 mirror 子命令的参数。
type options struct {
	port       int
	emu        string
	fps        int
	noInput    bool
	dryRun     bool
	debug      bool
	fmt        int
	dump       string
	logPath    string
	stats      bool
	dragSpeed  int
	scrollStep int
	hidpi      int
}

func cmdMirror(args []string) int {
	fs := flag.NewFlagSet("mirror", flag.ExitOnError)
	var o options
	fs.IntVar(&o.port, "port", 0, "模拟器 hdc 端口（默认自动探测）")
	fs.StringVar(&o.emu, "emu", "", "模拟器实例名（端口探测不到时用它启动）")
	fs.IntVar(&o.fps, "fps", 60, "最高帧率（模拟器源就是 60）")
	fs.BoolVar(&o.noInput, "no-input", false, "只看画面，不转发输入")
	fs.BoolVar(&o.dryRun, "dry-run", false, "打印要注入的命令而不真的执行")
	fs.BoolVar(&o.debug, "debug", false, "输出调试信息")
	fs.IntVar(&o.fmt, "fmt", 32, "Kitty 图像格式：32=RGBA，24=RGB")
	fs.StringVar(&o.dump, "dump", "", "把第一帧缩放结果写成 PNG（调试用）")
	fs.StringVar(&o.logPath, "log", "", "-debug 的日志文件（默认创建唯一临时文件）")
	fs.BoolVar(&o.stats, "stats", false, "每 2 秒打一次帧率与分段耗时")
	fs.IntVar(&o.dragSpeed, "drag-speed", defaultDragSpeed,
		"拖动时允许的最大手指速度（设备像素/秒）。过高会惯性滑过头；默认 250")
	fs.IntVar(&o.hidpi, "hidpi", 1,
		"超采样倍数：图像按 N 倍像素绘制，由终端缩小。2 更清晰但翻倍开销")
	fs.IntVar(&o.scrollStep, "scroll-step", defaultScrollStep,
		"滚轮每格滚动 = 屏高/该值。值越大滚得越少；默认 32")
	fs.Usage = func() {
		fmt.Fprintf(os.Stderr, `用法：
  rex-ohos [flags]              镜像模式（在 Rex 窗格里显示并操作模拟器）
  rex-ohos shot [-o 文件]       截一张图，打印路径
  rex-ohos ui [-all|-json]      打印控件树（含中心坐标）
  rex-ohos click --id <控件>    按控件 id 点击
  rex-ohos click --text <文本>  按文本点击
  rex-ohos click <x> <y>        按坐标点击
  rex-ohos text <文字>          输入文字（ASCII 和中文都行）
  rex-ohos swipe <方向>         滑动：up/down/left/right（-d 距离）
  rex-ohos key <名称>           按键：back/home/power/enter/up/down…
  rex-ohos launch <包名>        按包名拉起应用
  rex-ohos wait --text <文本>   等界面出现某控件（--gone 等它消失）
  rex-ohos up [实例名]          无窗口启动模拟器并导出画面
  rex-ohos doctor               环境自检

`)
		fs.PrintDefaults()
	}
	_ = fs.Parse(args)

	port, err := resolvePort(o.port)
	if err != nil {
		fmt.Fprintf(os.Stderr, "❌ %v\n", err)
		if o.emu != "" {
			fmt.Fprintf(os.Stderr, "   试试：rex-ohos up %s\n", o.emu)
		} else {
			fmt.Fprintln(os.Stderr, "   试试：rex-ohos up \"Pura 90 Pro\"")
		}
		return 1
	}

	src, err := OpenFrameSource(port)
	if err != nil {
		fmt.Fprintf(os.Stderr, "❌ %v\n", err)
		return 1
	}
	defer src.Close()

	hdr, err := src.Header()
	if err != nil {
		fmt.Fprintf(os.Stderr, "❌ 帧头异常：%v\n", err)
		return 1
	}

	// 终端准备
	raw, err := enterRawMode(int(os.Stdin.Fd()))
	if err != nil {
		fmt.Fprintf(os.Stderr, "❌ 无法切换终端到 raw 模式：%v\n", err)
		return 1
	}
	defer raw.Restore()

	out := os.Stdout
	kw := NewKittyWriter(out)
	if o.fmt == 24 || o.fmt == 32 {
		kw.Format = o.fmt
	}
	if err := kw.EnterAltScreen(); err != nil {
		fmt.Fprintf(os.Stderr, "❌ 写终端失败：%v\n", err)
		return 1
	}
	defer kw.LeaveAltScreen()

	// 开启 SGR 鼠标上报，并尝试 kitty 的像素级坐标（?1016）。
	// 不支持 ?1016 的终端会直接忽略，坐标自动退回格子单位。
	if !o.noInput {
		_, _ = writeStr(out, "\x1b[?1002h\x1b[?1006h\x1b[?1016h")
		defer func() { _, _ = writeStr(out, "\x1b[?1002l\x1b[?1006l\x1b[?1016l") }()
	}

	// 输入通道
	var dev *Device
	if !o.noInput {
		dev, err = NewDevice(port)
		if err != nil {
			fmt.Fprintf(os.Stderr, "⚠️  输入转发不可用：%v\n", err)
		} else {
			defer dev.Close()
			dev.DryRun = o.dryRun
			if o.dragSpeed > 0 {
				dev.DragSpeed = o.dragSpeed
			}
		}
	}

	// 格子像素尺寸与鼠标坐标模式，优先级：
	//   1. 问 Rex 自己（唯一能给真实像素的地方）
	//   2. TIOCGWINSZ 的 xpixel/ypixel
	//   3. CSI 16 t（注意：很多终端这里回的是"点"，不一定等于像素）
	//   4. 8x16 兜底
	cw, ch, pixelMouse, rexOK := rexGeometry()
	cellSrc := "Rex API"
	if !rexOK {
		cw = 0
		if w, h, src := cellSizeFromWinsize(); w > 0 {
			cw, ch, cellSrc = w, h, src
		} else if w, h, ok := queryCellSize(int(os.Stdin.Fd())); ok {
			cw, ch, cellSrc = w, h, "CSI 16t"
		} else {
			cw, ch, cellSrc = 8, 16, "默认值"
		}
	}

	m := &mirror{
		src:  src,
		kw:   kw,
		dev:  dev,
		opts: o,
		last: ^uint32(0),
		img:  nil,
		srcW: int(hdr.Width),
		srcH: int(hdr.Height),

		pixelMouse: pixelMouse,
		hidpi:      max(1, min(o.hidpi, 4)),
	}
	// 格子尺寸用原子值保存：watcher 和主循环都会读写
	m.cw.Store(int64(cw))
	m.ch.Store(int64(ch))

	// 调试日志一律写文件：写终端会推动光标、把画面顶上去，点击坐标就跟着偏。
	if o.debug || o.stats {
		path := o.logPath
		var f *os.File
		var ferr error
		if path == "" {
			f, ferr = os.CreateTemp("", "rex-ohos-*.log")
		} else {
			f, ferr = os.OpenFile(path, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0600)
		}
		if ferr == nil {
			_ = f.Chmod(0600)
			m.log = f
			fmt.Fprintf(os.Stderr, "日志文件：%s\n", f.Name())
			defer f.Close()
		} else {
			fmt.Fprintf(os.Stderr, "⚠️  打不开日志 %s：%v\n", path, ferr)
		}
	}
	if m.dev != nil {
		m.dev.Log = m.log
	}
	m.logf("rex-ohos 启动，端口 %d，源 %dx%d，格 %dx%d（来源 %s），像素鼠标 %v，输入通道 %v\n",
		port, m.srcW, m.srcH, cw, ch, cellSrc, pixelMouse, m.dev != nil)

	// 文字/按键发送队列：单 worker 保序
	m.textCh = make(chan textItem, 64)
	go m.textWorker()

	// 退出信号
	sigc := make(chan os.Signal, 1)
	signal.Notify(sigc, syscall.SIGINT, syscall.SIGTERM, syscall.SIGWINCH)
	go func() {
		for s := range sigc {
			if s == syscall.SIGWINCH {
				m.needResize.Store(true)
				continue
			}
			m.quit.Store(true)
			return
		}
	}()

	// 格子尺寸跟踪：窗格被显示 / 字体变了，Rex 报的值都会变
	go m.watchCellSize()

	// stdin 事件循环
	if !o.noInput {
		go m.readInput()
	}

	if err := m.run(); err != nil {
		fmt.Fprintf(os.Stderr, "❌ %v\n", err)
		return 1
	}
	m.drainText(2 * time.Second)
	return 0
}

// textItem 是文字发送队列里的一项：要么是一批文字，要么是一个按键。
// 两者共用一条 FIFO，顺序才有保证。
type textItem struct {
	text string
	key  int
}

// inputMap 是一次 resize 产出的**不可变**几何快照。
//
// 渲染线程算好之后整块发布，输入线程每次事件只加载一次、用完即弃。
// 这样不会出现"用旧几何做命中测试、却用新几何换算坐标"的撕裂——窗格
// 缩放、格子尺寸被 watcher 校正时，这种撕裂是会真实发生的。
type cellGeometry struct {
	cw, ch     int
	pixelMouse bool
}

type inputMap struct {
	pixelMouse bool
	acol, arow int
	imgCols    int
	imgRows    int
	imgOffX    int
	imgOffY    int
	dispW      int
	dispH      int
	srcW       int
	srcH       int
	realW      int
	realH      int
}

// mirror 是主循环。
type mirror struct {
	src  *FrameSource
	kw   *KittyWriter
	dev  *Device
	opts options
	last uint32
	img  *Image
	srcW int
	srcH int
	// 图像占用的格子数与锚点（1 起）。绘制和命中测试都以这一组数为准，
	// 这样即使终端把像素尺寸报得不准，两边也不会各算一套。
	imgCols    int
	imgRows    int
	acol       int
	arow       int
	termCols   int
	termRows   int
	cw         atomicInt64              // 单格像素宽（真实设备像素，不是"点"）
	ch         atomicInt64              // 单格像素高；watcher 与主循环都会碰，必须原子
	pixelMouse bool                     // 鼠标事件带的是像素坐标还是格子坐标
	hidpi      int                      // 超采样倍数：绘制用 N 倍像素，占位仍是 ncols×nrows 格
	pressed    atomicBool               // 当前是否按着（主循环和输入线程都会碰）
	imap       atomic.Pointer[inputMap] // 发布给输入线程的不可变几何
	snap       []byte                   // 复用：防撕裂的帧快照

	// 打字要攒一下再发：每个字符单独跑一次 hdc 要 80ms，攒成一句只花一次。
	// 所有文字批次和按键都投进同一个 channel 由单个 worker 顺序发送，
	// 否则 Enter 可能抢在自己前面的文字之前发出去。
	textMu    sync.Mutex
	textBuf   strings.Builder
	textTimer *time.Timer
	textGen   int           // 每来一个字符 +1，用来识别过期的定时回调
	textCh    chan textItem // 交给 textWorker 顺序发送
	imgOffX   int           // 图像左上角在窗格内的像素偏移
	imgOffY   int
	imgW      int // 图像像素尺寸
	imgH      int
	log       *os.File
	frame     int64

	pendingGeometry atomic.Pointer[cellGeometry]
	cellDirty       atomicBool
	textInFlight    atomicInt64
	lastFrameAt     time.Time
	staleWarned     bool

	quit       atomicBool
	needResize atomicBool
}

func (m *mirror) run() error {
	m.resize()
	if m.lastFrameAt.IsZero() {
		m.lastFrameAt = time.Now()
	}

	// 目标帧间隔。注意这里只是"上限"：有新帧就立刻画，不会干等下一个 tick。
	interval := time.Second / time.Duration(max(1, m.opts.fps))
	next := time.Now()

	var (
		statAt    = time.Now()
		rendered  int
		scaleSum  time.Duration
		encodeSum time.Duration
		writeSum  time.Duration
		wireBytes int
	)

	for {
		if m.quit.Load() {
			m.flushText()
			m.releaseTouch()
			return nil
		}
		if m.cellDirty.Swap(false) {
			if g := m.pendingGeometry.Load(); g != nil {
				m.cw.Store(int64(g.cw))
				m.ch.Store(int64(g.ch))
				m.pixelMouse = g.pixelMouse
				m.resize()
				m.last = ^uint32(0)
			}
		}
		if m.needResize.Swap(false) {
			m.resize()
			m.last = ^uint32(0)
		}
		// 统计按时间触发，不依赖"绘制成功"：画面冻结或一直不出帧时，
		// 这里仍会每 2 秒报一次 0 fps，正是需要被看见的状态。
		if m.opts.stats && time.Since(statAt) >= 2*time.Second {
			el := time.Since(statAt).Seconds()
			m.logf("[stat] 渲染 %.1f fps（上限 %d），scale %.2fms，编码 %.2fms，写 %.2fms，单帧 %.1f KB（含控制序列）\n",
				float64(rendered)/el, m.opts.fps,
				float64(scaleSum.Microseconds())/1000/float64(max(1, rendered)),
				float64(encodeSum.Microseconds())/1000/float64(max(1, rendered)),
				float64(writeSum.Microseconds())/1000/float64(max(1, rendered)),
				float64(wireBytes)/1024/float64(max(1, rendered)))
			statAt, rendered, scaleSum, encodeSum, writeSum, wireBytes = time.Now(), 0, 0, 0, 0, 0
		}

		hdr, err := m.src.Header()
		if err != nil {
			time.Sleep(4 * time.Millisecond)
			continue
		}
		if (hdr.Ready == 0 || hdr.Seq == m.last) && !m.lastFrameAt.IsZero() && time.Since(m.lastFrameAt) > 5*time.Second && !m.staleWarned {
			m.logf("[frame] 超过 5 秒没有新帧，设备可能已断开\n")
			m.staleWarned = true
		}
		if hdr.Ready == 0 {
			time.Sleep(4 * time.Millisecond)
			continue
		}
		if hdr.Seq == m.last {
			time.Sleep(500 * time.Microsecond)
			continue
		}
		// 有新帧，但还没到允许绘制的时刻。
		// 这里必须"一次睡到位"：早先每轮只睡 1ms 再回来查，光睡眠粒度的
		// 误差就把 60fps 硬生生拖到 47fps。
		if wait := time.Until(next); wait > 0 {
			if wait > 2*time.Millisecond {
				time.Sleep(wait - time.Millisecond)
			} else {
				time.Sleep(wait)
			}
			continue
		}
		m.last = hdr.Seq

		if int(hdr.Width) != m.srcW || int(hdr.Height) != m.srcH {
			m.srcW, m.srcH = int(hdr.Width), int(hdr.Height)
			m.resize()
		}

		// 从共享内存拷一份不会撕裂的快照再缩放：那块缓冲区模拟器正在写，
		// 直接读会拿到"半新半旧"的帧，拖动时看到的就是抖动/横条。
		if cap(m.snap) < int(hdr.Payload) {
			m.snap = make([]byte, hdr.Payload)
		}
		var px []byte
		var ok bool
		hdr, px, ok = m.src.Snapshot(hdr, m.snap[:hdr.Payload])
		if !ok {
			continue
		}
		m.lastFrameAt = time.Now()
		m.staleWarned = false
		start := time.Now()
		sc0 := start
		if m.img == nil {
			// 窗格还没拿到有效尺寸（cols/rows 为 0），resize 提前返回、
			// img 仍为 nil，这里必须跳过，否则 Scale 里解引用直接 panic。
			continue
		}
		if err := Scale(px, m.srcW, m.srcH, m.img); err != nil {
			continue
		}
		scaleSum += time.Since(sc0)

		// -dump 是一次性动作：成功才报路径，失败也只报失败，不谎报"已写出"
		if m.opts.dump != "" {
			if err := dumpScaled(m.opts.dump, m.img); err != nil {
				m.logf("写 PNG 失败：%v\n", err)
			} else {
				m.logf("已写出 %s（%dx%d）\n", m.opts.dump, m.img.W, m.img.H)
			}
			m.opts.dump = ""
		}
		if err := m.kw.Draw(m.img, m.acol, m.arow, m.imgCols, m.imgRows); err != nil {
			return err
		}
		encodeSum += m.kw.LastEncode
		writeSum += m.kw.LastWrite
		wireBytes += m.kw.LastBytes
		m.frame++
		rendered++

		// 节拍按"这一帧开始处理的时刻"推进，不能按结束时刻，否则我们自己的
		// 处理耗时会被叠加进帧间隔：60fps 的源会硬生生掉成 47fps。
		next = start.Add(interval)
		if next.Before(time.Now()) {
			next = time.Now()
		}

	}
}

// releaseTouch 退出前把还按着的手指抬起来，免得模拟器一直停在按下状态。
func (m *mirror) releaseTouch() {
	if m.dev == nil || !m.pressed.Load() {
		return
	}
	rx, ry := m.dev.LastTouch()
	if m.dev.TouchUp(rx, ry) == nil {
		m.pressed.Store(false)
		return
	}
	if m.dev.TouchUp(rx, ry) == nil {
		m.pressed.Store(false)
	}
}

// watchCellSize 定期回问 Rex 真实的格子像素尺寸。
//
// 窗格没被任何客户端显示时，Rex 的 size 会返回占位值 8x16；一旦窗格真的
// 出现在屏幕上，才变成真实值（实测 14x32）。启动时窗格常常还是"隐藏"的，
// 所以必须持续校正，不能只问一次。
func (m *mirror) watchCellSize() {
	backoff := time.Second
	for !m.quit.Load() {
		cw, ch, pixelMouse, ok := rexGeometry()
		if ok && cw > 0 && ch > 0 {
			g := &cellGeometry{cw: cw, ch: ch, pixelMouse: pixelMouse}
			prev := m.pendingGeometry.Load()
			if prev == nil || *prev != *g {
				m.pendingGeometry.Store(g)
				m.cellDirty.Store(true)
			}
			time.Sleep(time.Second)
			backoff = time.Second
		} else {
			time.Sleep(backoff)
			backoff = min(backoff*2, 8*time.Second)
		}
	}
}

// fitCells 算出让源图等比铺满窗格所需的格子数。
//
// 关键是 cw/ch 必须是终端的"真实设备像素"尺寸。搞错会出现两种典型症状：
//   - 比率偏了 -> 图片被终端按真实格子二次缩放，看起来变形
//   - 数值偏小 -> 图片像素远小于格子覆盖的像素，细节糊成一片
func fitCells(termCols, termRows, cw, ch, srcW, srcH int) (ncols, nrows int) {
	if termCols <= 0 || termRows <= 0 || cw <= 0 || ch <= 0 || srcW <= 0 || srcH <= 0 {
		return 1, 1
	}
	availW, availH := termCols*cw, termRows*ch
	ncols, nrows = termCols, termRows
	if srcW*availH > srcH*availW {
		// 源图相对窗格更"宽"：横向铺满，高度按比例收
		nrows = max(1, (2*availW*srcH+srcW*ch)/(2*srcW*ch))
	} else {
		// 源图相对窗格更"高"：纵向铺满，宽度按比例收
		ncols = max(1, (2*availH*srcW+srcH*cw)/(2*srcH*cw))
	}
	return min(ncols, termCols), min(nrows, termRows)
}

// resize 依据当前窗格尺寸重算输出图大小与锚点。
//
// 计算全部以"格子"为单位：图像宽高都取整数个格子，锚点也是格子坐标。
// 像素尺寸只用来决定缩放的采样密度，不参与命中测试——否则像素取整的
// 误差会一点点积累成明显的点击偏移。
func (m *mirror) resize() {
	ws, err := GetWinSize(int(os.Stdout.Fd()))
	if err != nil {
		return
	}
	m.termCols, m.termRows = int(ws.Col), int(ws.Row)
	if m.termCols == 0 || m.termRows == 0 || m.srcW == 0 || m.srcH == 0 {
		return
	}

	cw, ch := int(m.cw.Load()), int(m.ch.Load())
	if cw <= 0 || ch <= 0 {
		cw, ch = 8, 16
	}

	// 等比塞进窗格：先看源图相对窗格是“偏高”还是“偏宽”，再算另一维要多少格。
	availW, availH := m.termCols*cw, m.termRows*ch
	ncols, nrows := m.termCols, m.termRows
	if m.srcW*availH > m.srcH*availW {
		// 源图比窗格更宽，横向铺满，高度按比例算
		nrows = max(1, (2*availW*m.srcH+m.srcW*ch)/(2*m.srcW*ch))
	} else {
		// 源图比窗格更高，纵向铺满，宽度按比例算
		ncols = max(1, (2*availH*m.srcW+m.srcH*cw)/(2*m.srcH*cw))
	}
	ncols = min(ncols, m.termCols)
	nrows = min(nrows, m.termRows)

	m.imgCols, m.imgRows = ncols, nrows
	m.acol = (m.termCols-ncols)/2 + 1
	m.arow = (m.termRows-nrows)/2 + 1

	// 图像的像素尺寸正好是这些格子覆盖的像素，避免终端再做一次缩放
	// imgW/imgH 是图像在终端像素空间里的**显示尺寸**，命中测试用它；
	// 绘制缓冲可以按 hidpi 放大，交给终端缩小，等效于超采样抗锯齿。
	w, h := ncols*cw, nrows*ch
	m.imgW, m.imgH = w, h
	m.imgOffX = (m.termCols - ncols) / 2 * cw
	m.imgOffY = (m.termRows - nrows) / 2 * ch
	bufW, bufH := w*m.hidpi, h*m.hidpi
	if m.img == nil || m.img.W != bufW || m.img.H != bufH {
		m.img = newImage(bufW, bufH)
	}
	m.logf("[geom] 窗格 %dx%d 格，显示 %dx%d 像素 / 绘制缓冲 %dx%d（超采样 %d×）= %dx%d 格，锚点 (%d,%d) 偏移 (%d,%d)，源 %dx%d\n",
		m.termCols, m.termRows, w, h, bufW, bufH, m.hidpi, ncols, nrows, m.acol, m.arow, m.imgOffX, m.imgOffY, m.srcW, m.srcH)

	// 几何算完再整块发布给输入线程，避免它读到算了一半的字段
	im := &inputMap{
		pixelMouse: m.pixelMouse,
		acol:       m.acol,
		arow:       m.arow,
		imgCols:    m.imgCols,
		imgRows:    m.imgRows,
		imgOffX:    m.imgOffX,
		imgOffY:    m.imgOffY,
		dispW:      w,
		dispH:      h,
		srcW:       m.srcW,
		srcH:       m.srcH,
	}
	if m.dev != nil {
		im.realW, im.realH = m.dev.RealW, m.dev.RealH
	}
	m.imap.Store(im)
}

// readInput 读 stdin，把鼠标键盘事件转成设备操作。
func (m *mirror) readInput() {
	buf := make([]byte, 4096)
	p := &InputParser{}
	for {
		n, err := os.Stdin.Read(buf)
		if n > 0 {
			for _, ev := range p.Feed(buf[:n]) {
				m.handle(ev)
			}
		}
		if err != nil {
			m.quit.Store(true)
			return
		}
	}
}

func (m *mirror) handle(ev Event) {
	if ev.Kind == EvText {
		m.logf("[ev] text(%d 字)\n", utf8.RuneCountInString(ev.Text))
	} else {
		m.logf("[ev] %s\n", ev)
	}
	if ev.Kind == EvQuit {
		m.quit.Store(true)
		return
	}
	switch ev.Kind {
	case EvText:
		m.queueText(ev.Text)
		return
	case EvKey:
		if ev.Code == keyEscape {
			// Esc 不直接退出，避免误触
			return
		}
		if m.dev != nil {
			m.sendKey(ev.Code) // 内部先冲文字批，再排按键
		}
		return
	}
	if m.dev == nil {
		return
	}
	x, y, ok := m.toDevice(ev.Col, ev.Row, false)
	if !ok {
		// 手势进行中越界不能直接丢事件：拖出图像再松手的话，up 会被丢弃，
		// 模拟器那边的手指就永远按着不放了。夹到图像边缘继续走完手势。
		if !m.pressed.Load() {
			return
		}
		x, y, _ = m.toDevice(ev.Col, ev.Row, true)
	}
	if ev.Kind == EvWheel {
		if m.pressed.Load() {
			// 手指还按着时插一个滚动，会让滚轮的 -g 和拖动的手势打架
			return
		}
		// 一格滚轮 = 屏高/scrollStep。尺寸取自几何快照，不读渲染线程的字段。
		im := m.imap.Load()
		if im == nil {
			return
		}
		dyStream := im.srcH / max(1, m.opts.scrollStep)
		dy := dyStream
		if im.realH > 0 && im.srcH > 0 {
			dy = dyStream * im.realH / im.srcH
		}
		if ev.Amount < 0 {
			dy = -dy
		}
		m.dev.Scroll(x, y, -dy)
		return
	}
	m.applyGesture(m.dev, ev, x, y)
}

// touchSink 是手势能产生的三类触摸动作，入参都是**设备坐标**。
type touchSink interface {
	TouchDown(rx, ry int) error
	TouchMove(rx, ry int)
	TouchUp(rx, ry int) error
}

// applyGesture 把鼠标事件翻译成触摸指令。
//
// 必须严格 down -> move* -> up，绝不额外补一次点击：早先在 up 时又发了一次
// `uinput -T -c`，等于"一个没松手的手势 + 一次额外点击"，动画会播两遍。
func (m *mirror) applyGesture(sink touchSink, ev Event, x, y int) {
	switch ev.Kind {
	case EvDown:
		if ev.Btn != 0 {
			return
		}
		if m.pressed.Load() {
			// 上一个手势没收到 up 就先补上，避免叠两根手指
			if sink.TouchUp(x, y) != nil {
				return
			}
			m.pressed.Store(false)
		}
		if sink.TouchDown(x, y) == nil {
			m.pressed.Store(true)
		}
	case EvMove:
		if !m.pressed.Load() {
			return
		}
		sink.TouchMove(x, y)
	case EvUp:
		if ev.Btn != 0 {
			// 右键松手不能把左键拖动结束掉
			return
		}
		if !m.pressed.Load() {
			return
		}
		if sink.TouchUp(x, y) == nil {
			m.pressed.Store(false)
		}
	case EvWheel:
		// 滚轮是独立的滑动手势，由 handle 单独处理
	}
}

// toDevice 把鼠标事件坐标换算成设备坐标，全程只用一个几何快照。
//
// clamp=true 时把越界坐标夹到图像边缘，用于手势进行中的事件
// （保证 down/move/up 严格配对）。
func (m *mirror) toDevice(col, row int, clamp bool) (rx, ry int, ok bool) {
	im := m.imap.Load()
	if im == nil || im.dispW <= 0 || im.dispH <= 0 {
		return 0, 0, false
	}

	var sx, sy int
	if im.pixelMouse {
		px := col - 1 - im.imgOffX
		py := row - 1 - im.imgOffY
		if clamp {
			px = min(max(px, 0), im.dispW-1)
			py = min(max(py, 0), im.dispH-1)
		} else if px < 0 || py < 0 || px >= im.dispW || py >= im.dispH {
			return 0, 0, false
		}
		sx = px * im.srcW / im.dispW
		sy = py * im.srcH / im.dispH
	} else {
		if im.imgCols <= 0 || im.imgRows <= 0 {
			return 0, 0, false
		}
		rc := col - im.acol
		rr := row - im.arow
		if clamp {
			rc = min(max(rc, 0), im.imgCols-1)
			rr = min(max(rr, 0), im.imgRows-1)
		} else if rc < 0 || rr < 0 || rc >= im.imgCols || rr >= im.imgRows {
			return 0, 0, false
		}
		sx = (2*rc + 1) * im.srcW / (2 * im.imgCols)
		sy = (2*rr + 1) * im.srcH / (2 * im.imgRows)
	}

	// 流分辨率 → 设备分辨率
	rx, ry = sx, sy
	if im.realW > 0 && im.realH > 0 && im.srcW > 0 && im.srcH > 0 {
		rx = sx * im.realW / im.srcW
		ry = sy * im.realH / im.srcH
	}
	return rx, ry, true
}

// queueText 累积文字，停顿 40ms 后一次性投进发送队列。
func (m *mirror) queueText(s string) {
	if m.dev == nil {
		return
	}
	m.textMu.Lock()
	defer m.textMu.Unlock()
	m.textBuf.WriteString(s)
	m.textGen++
	gen := m.textGen
	// 必须 Stop 旧的再新建：AfterFunc 的回调闭包捕获的是创建时的 gen，
	// 直接 Reset 会让回调永远带着旧代际，触发时代际不匹配就静默返回，
	// 文字会一直卡在缓冲区里发不出去。
	if m.textTimer != nil {
		m.textTimer.Stop()
	}
	m.textTimer = time.AfterFunc(40*time.Millisecond, func() { m.flushTextGen(gen) })
}

// flushText 立刻把攒下的文字投进队列（退出前兜底用）。
func (m *mirror) flushText() {
	m.textMu.Lock()
	defer m.textMu.Unlock()
	m.publishTextLocked()
}

// flushTextGen 是定时回调。代际号对不上说明期间又打了字，这一批不该由
// 这个旧回调发出——否则会把下一批提前冲掉。
func (m *mirror) flushTextGen(gen int) {
	m.textMu.Lock()
	defer m.textMu.Unlock()
	if gen != m.textGen {
		return
	}
	if m.textTimer != nil {
		m.textTimer.Stop()
		m.textTimer = nil
	}
	m.publishTextLocked()
}

// publishTextLocked 把缓冲里的文字作为一批投进队列。调用方需持有 textMu。
func (m *mirror) publishTextLocked() {
	if m.textBuf.Len() == 0 {
		return
	}
	batch := m.textBuf.String()
	m.textBuf.Reset()
	m.textInFlight.v.Add(1)
	m.textCh <- textItem{text: batch}
}

// sendKey 先投递待发文字、再投递按键，保证 Enter 不会抢在文字前面。
func (m *mirror) sendKey(code int) {
	m.textMu.Lock()
	defer m.textMu.Unlock()
	m.publishTextLocked()
	m.textInFlight.v.Add(1)
	m.textCh <- textItem{key: code}
}

// drainText 退出前给发送队列一点时间排空，免得最后一句字没送出去。
func (m *mirror) drainText(timeout time.Duration) {
	if m.textCh == nil {
		return
	}
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if len(m.textCh) == 0 && m.textInFlight.Load() == 0 {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// textWorker 是唯一往设备送文字和按键的协程，FIFO 顺序天然保序。
func (m *mirror) textWorker() {
	for it := range m.textCh {
		if m.dev == nil {
			m.textInFlight.v.Add(-1)
			continue
		}
		if it.text != "" {
			m.dev.Text(it.text)
		}
		if it.key != 0 {
			_ = m.dev.Key(it.key)
		}
		m.textInFlight.v.Add(-1)
	}
}

// logf 写调试日志。绝不写 stdout/stderr：那会把光标推走、把画面顶上去。
func (m *mirror) logf(format string, args ...any) {
	if m.log == nil {
		return
	}
	fmt.Fprintf(m.log, format, args...)
}

// resolvePort 决定要连哪个 hdc 端口。
func resolvePort(given int) (int, error) {
	if given > 0 {
		return given, nil
	}
	if p := portFromHDC(); p > 0 {
		return p, nil
	}
	return 0, errors.New("没有找到正在运行的模拟器；先 `rex-ohos up` 启动一个，或用 -port 指定端口")
}

// portFromHDC 从 hdc list targets 里挑一个 127.0.0.1:<port>。
func portFromHDC() int {
	hdc, err := findHDC()
	if err != nil {
		return 0
	}
	out, err := exec.Command(hdc, "list", "targets").Output()
	if err != nil {
		return 0
	}
	for _, line := range strings.Split(string(out), "\n") {
		line = strings.TrimSpace(line)
		if host, p, ok := strings.Cut(line, ":"); ok && host == "127.0.0.1" {
			if n, err := strconv.Atoi(strings.TrimSpace(p)); err == nil && n > 0 {
				return n
			}
		}
	}
	return 0
}

// cmdUp 启动一个带 -streamOutput 的模拟器实例。
func cmdUp(args []string) int {
	fs := flag.NewFlagSet("up", flag.ExitOnError)
	port := fs.Int("port", 12345, "hdc 端口（同时决定共享内存名）")
	window := fs.Bool("window", false, "同时显示模拟器自身窗口")
	_ = fs.Parse(args)

	name := fs.Arg(0)
	if name == "" {
		name = "Pura 90 Pro"
	}
	// 实例名是单独一个 argv，不经过 shell，但还是挡一下以 "-" 开头的输入，
	// 免得被模拟器当成别的命令行开关。
	if strings.HasPrefix(name, "-") {
		fmt.Fprintf(os.Stderr, "❌ 实例名不能以 - 开头：%q\n", name)
		return 1
	}
	exe, root, err := emulatorPaths()
	if err != nil {
		fmt.Fprintf(os.Stderr, "❌ %v\n", err)
		return 1
	}

	emuArgs := []string{"-start", name, "-instancePath", root, "-streamOutput",
		"-hdcPort", strconv.Itoa(*port)}
	if !*window {
		emuArgs = append(emuArgs, "-noWindow")
	}
	cmd := exec.Command(exe, emuArgs...)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		fmt.Fprintf(os.Stderr, "❌ 启动模拟器失败：%v\n", err)
		return 1
	}
	fmt.Fprintf(os.Stderr, "▶ 模拟器「%s」正在启动，hdc 端口 %d\n", name, *port)
	fmt.Fprintf(os.Stderr, "  等它开机完成后运行：rex-ohos -port %d\n", *port)
	return 0
}

func emulatorPaths() (exe, instanceRoot string, err error) {
	exe = "/Applications/DevEco-Studio.app/Contents/tools/emulator/Emulator"
	if _, e := os.Stat(exe); e != nil {
		return "", "", fmt.Errorf("找不到模拟器可执行文件：%s", exe)
	}
	home, _ := os.UserHomeDir()
	instanceRoot = home + "/.Huawei/Emulator/deployed"
	return exe, instanceRoot, nil
}

// cmdDoctor 打印环境自检信息。
func cmdDoctor() int {
	fmt.Printf("rex-ohos %s\n\n", version)

	if hdc, err := findHDC(); err != nil {
		fmt.Printf("hdc        ❌ %v\n", err)
	} else {
		fmt.Printf("hdc        ✅ %s\n", hdc)
	}
	if exe, _, err := emulatorPaths(); err != nil {
		fmt.Printf("emulator   ❌ %v\n", err)
	} else {
		fmt.Printf("emulator   ✅ %s\n", exe)
	}
	if port := portFromHDC(); port > 0 {
		fmt.Printf("设备端口    ✅ 127.0.0.1:%d\n", port)
		if src, err := OpenFrameSource(port); err != nil {
			fmt.Printf("画面通道    ❌ %v\n", err)
		} else {
			h, _ := src.Header()
			fmt.Printf("画面通道    ✅ %dx%d，第 %d 帧，段长 %d 字节\n",
				h.Width, h.Height, h.Seq, src.Size())
			src.Close()
		}
	} else {
		fmt.Printf("设备端口    ⚠️  没有运行中的模拟器\n")
	}
	ws, err := GetWinSize(int(os.Stdout.Fd()))
	if err != nil {
		fmt.Printf("终端窗格    ⚠️  %v\n", err)
	} else {
		fmt.Printf("终端窗格    %dx%d 格，%dx%d 像素\n", ws.Col, ws.Row, ws.Xpixel, ws.Ypixel)
	}
	return 0
}

func writeStr(f *os.File, s string) (int, error) { return f.WriteString(s) }
