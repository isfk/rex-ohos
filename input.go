package main

// input.go —— 解析来自 Rex 窗格的鼠标 / 键盘事件。
//
// 我们开启 SGR 鼠标上报（?1002 拖拽 + ?1006 SGR），Rex 会把点击、拖动、
// 滚轮变成 ESC[<b;x;yM 这样的序列送到 stdin。键位则主要转发导航类按键。

import (
	"fmt"
	"strconv"
	"unicode/utf8"
)

type EventKind int

const (
	EvNone     EventKind = iota
	EvDown               // 手指按下
	EvMove               // 拖动中
	EvUp                 // 抬手
	EvWheel              // 滚轮，Amount 为 ±1
	EvKey                // 按键，Code 是 OHOS keycode
	EvQuit               // Ctrl-C / Ctrl-D，退出镜像
	EvText               // 可打印 ASCII 字符，Text 有值
	EvNonASCII           // 收到了设备端送不进去的字符（只用于提示）
)

// Event 是解析出来的原始终端事件，坐标是字符格子（1 起）。
type Event struct {
	Kind   EventKind
	Btn    int // 0 左 1 中 2 右
	Col    int
	Row    int
	Amount int
	Code   int
	Text   string
}

// InputParser 增量解析 stdin 字节流。
type InputParser struct {
	buf []byte
}

// Feed 追加数据，返回解析出的事件。
func (p *InputParser) Feed(b []byte) []Event {
	p.buf = append(p.buf, b...)
	var out []Event
	for {
		ev, n, ok := p.parseOne()
		if !ok {
			break
		}
		p.buf = p.buf[n:]
		if ev.Kind != EvNone {
			out = append(out, ev)
		}
	}
	// 防止异常数据把缓冲撑爆
	if len(p.buf) > 64 {
		p.buf = p.buf[len(p.buf)-8:]
	}
	return out
}

func (p *InputParser) parseOne() (Event, int, bool) {
	if len(p.buf) == 0 {
		return Event{}, 0, false
	}
	b := p.buf[0]

	// raw 模式关掉了 ISIG，Ctrl-C 只能靠字节自己认
	if b == 0x03 || b == 0x04 {
		return Event{Kind: EvQuit}, 1, true
	}

	// 控制字符映射成手机上的按键
	switch b {
	case 0x7f, 0x08:
		return Event{Kind: EvKey, Code: keyDel}, 1, true
	case 0x0d, 0x0a:
		return Event{Kind: EvKey, Code: keyEnter}, 1, true
	case 0x09:
		return Event{Kind: EvKey, Code: keyTab}, 1, true
	}

	if b >= 0x20 && b < 0x7f {
		// 可打印 ASCII，直接当文字送进模拟器
		return Event{Kind: EvText, Text: string(rune(b))}, 1, true
	}
	if b >= 0x80 {
		// 非 ASCII（中文等）：uinput -K -t 吃不下，但 uitest 可以，
		// 由 Device.Text 按字符类型分流。
		if !utf8.FullRune(p.buf) {
			return Event{}, 0, false // 还没收全，等后续字节
		}
		r, size := utf8.DecodeRune(p.buf)
		if r == utf8.RuneError && size <= 1 {
			return Event{}, 1, true // 非法字节，丢掉
		}
		return Event{Kind: EvText, Text: string(r)}, size, true
	}
	if b != 0x1b {
		// 其余控制字符忽略
		return Event{}, 1, true
	}
	if len(p.buf) < 2 {
		return Event{}, 0, false
	}
	switch p.buf[1] {
	case '[':
		return p.parseCSI()
	case 'O':
		if len(p.buf) < 3 {
			return Event{}, 0, false
		}
		return p.parseSS3(p.buf[2]), 3, true
	default:
		return Event{Kind: EvKey, Code: keyEscape}, 2, true
	}
}

// parseCSI 处理 ESC [ ... 形式的序列。
func (p *InputParser) parseCSI() (Event, int, bool) {
	// 找到终止字节（0x40-0x7e）
	end := -1
	for i := 2; i < len(p.buf); i++ {
		c := p.buf[i]
		if c >= 0x40 && c <= 0x7e {
			end = i
			break
		}
	}
	if end < 0 {
		if len(p.buf) > 32 {
			return Event{}, len(p.buf), true
		}
		return Event{}, 0, false
	}
	body := string(p.buf[2:end])
	final := p.buf[end]
	n := end + 1

	// SGR 鼠标：ESC [ < b ; x ; y M/m
	if len(body) > 0 && body[0] == '<' {
		fields := splitFields(body[1:])
		if len(fields) == 3 {
			b, _ := strconv.Atoi(fields[0])
			x, _ := strconv.Atoi(fields[1])
			y, _ := strconv.Atoi(fields[2])
			return sgrMouse(b, x, y, final), n, true
		}
		return Event{}, n, true
	}

	// 导航键：ESC [ A/B/C/D/H/F —— 没有参数部分，末尾字节就是键
	if body == "" {
		if code, ok := csiKeys[final]; ok {
			return Event{Kind: EvKey, Code: code}, n, true
		}
	}
	if final == '~' {
		if code, ok := tildeKeys[body]; ok {
			return Event{Kind: EvKey, Code: code}, n, true
		}
	}
	return Event{}, n, true
}

func (p *InputParser) parseSS3(c byte) Event {
	code, ok := ss3Keys[c]
	if !ok {
		return Event{}
	}
	return Event{Kind: EvKey, Code: code}
}

func sgrMouse(b, x, y int, final byte) Event {
	// 滚轮：bit 6 置位
	if b&64 != 0 {
		amount := 1
		if b&1 != 0 {
			amount = -1
		}
		return Event{Kind: EvWheel, Col: x, Row: y, Amount: amount}
	}
	btn := b & 3
	// 拖拽时按钮位会带上 32（motion）
	moving := b&32 != 0
	switch {
	case moving:
		return Event{Kind: EvMove, Btn: btn, Col: x, Row: y}
	case final == 'm':
		return Event{Kind: EvUp, Btn: btn, Col: x, Row: y}
	default:
		return Event{Kind: EvDown, Btn: btn, Col: x, Row: y}
	}
}

func splitFields(s string) []string {
	var out []string
	cur := ""
	for _, c := range s {
		if c == ';' {
			out = append(out, cur)
			cur = ""
			continue
		}
		cur += string(c)
	}
	return append(out, cur)
}

// 常用按键到 OHOS keycode 的映射。
const (
	keyHome     = 1
	keyBack     = 2
	keyVolUp    = 16
	keyVolDown  = 17
	keyPower    = 18
	keyUp       = 2012
	keyDown     = 2013
	keyLeft     = 2014
	keyRight    = 2015
	keyTab      = 2049
	keySpace    = 2050
	keyEnter    = 2054
	keyDel      = 2055
	keyMenu     = 2067
	keyEscape   = 2070
	keyMoveHome = 2081
	keyMoveEnd  = 2082
)

// csiKeys 按 CSI 的末尾字节索引。
// 注意：ESC [ A 这种形式没有参数部分，查表必须用 final 而不是 body。
var csiKeys = map[byte]int{
	'A': keyUp, 'B': keyDown, 'C': keyRight, 'D': keyLeft,
	'H': keyMoveHome, 'F': keyMoveEnd,
}

var ss3Keys = map[byte]int{
	'A': keyUp, 'B': keyDown, 'C': keyRight, 'D': keyLeft,
	'H': keyMoveHome, 'F': keyMoveEnd,
}

var tildeKeys = map[string]int{
	"1": keyMoveHome, "7": keyMoveHome,
	"4": keyMoveEnd, "8": keyMoveEnd,
	"3": keyDel,
}

func (e Event) String() string {
	switch e.Kind {
	case EvDown:
		return fmt.Sprintf("down(%d,%d)", e.Col, e.Row)
	case EvUp:
		return fmt.Sprintf("up(%d,%d)", e.Col, e.Row)
	case EvMove:
		return fmt.Sprintf("move(%d,%d)", e.Col, e.Row)
	case EvWheel:
		return fmt.Sprintf("wheel(%d)", e.Amount)
	case EvKey:
		return fmt.Sprintf("key(%d)", e.Code)
	case EvText:
		return fmt.Sprintf("text(%q)", e.Text)

	}
	return "none"
}
