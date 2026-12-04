package main

// input_test.go —— 文字/按键解析。
//
// 设备端 `uinput -K -t` 只接受 ASCII，非 ASCII 会直接报错，所以解析层必须
// 把两类字符分开：可打印 ASCII 走文字通道，其余只能忽略并提示。

import "testing"

func feed(p *InputParser, s string) []Event {
	return p.Feed([]byte(s))
}

// TestTextASCII 可打印 ASCII 逐个变成文字事件。
func TestTextASCII(t *testing.T) {
	p := &InputParser{}
	evs := feed(p, "abc 123")
	var got string
	for _, e := range evs {
		if e.Kind != EvText {
			t.Fatalf("出现了非文字事件 %s", e)
		}
		got += e.Text
	}
	if got != "abc 123" {
		t.Fatalf("解析出 %q，期望 %q", got, "abc 123")
	}
}

// TestTextChinese 中文也要解析成文字事件（走 uitest 通道送进去），
// 且不能卡住后续输入。
func TestTextChinese(t *testing.T) {
	p := &InputParser{}
	evs := feed(p, "你好")
	if len(evs) != 2 {
		t.Fatalf("两个汉字应产生 2 个事件，实际 %d：%v", len(evs), evs)
	}
	if evs[0].Text != "你" || evs[1].Text != "好" {
		t.Fatalf("汉字解析错误：%v", evs)
	}
	// 后面紧跟的 ASCII 仍要正常解析
	evs = feed(p, "ok")
	if len(evs) != 2 || evs[0].Text != "o" || evs[1].Text != "k" {
		t.Fatalf("中文之后解析异常：%v", evs)
	}
}

// TestTextPartialUTF8 半个汉字要等后续字节，不能当成乱码吞掉。
func TestTextPartialUTF8(t *testing.T) {
	p := &InputParser{}
	full := []byte("好") // e5 a5 bd
	if evs := p.Feed(full[:2]); len(evs) != 0 {
		t.Fatalf("半截 UTF-8 不该产出事件，实际 %v", evs)
	}
	if evs := p.Feed(full[2:]); len(evs) != 1 || evs[0].Text != "好" {
		t.Fatalf("补齐后应产出 1 个文字事件，实际 %v", evs)
	}
}

// TestControlKeys 控制字符映射成手机按键。
func TestControlKeys(t *testing.T) {
	cases := []struct {
		in   byte
		code int
		name string
	}{
		{0x7f, keyDel, "DEL(0x7f)"},
		{0x08, keyDel, "BS(0x08)"},
		{0x0d, keyEnter, "CR"},
		{0x0a, keyEnter, "LF"},
		{0x09, keyTab, "TAB"},
	}
	for _, c := range cases {
		p := &InputParser{}
		evs := feed(p, string([]byte{c.in}))
		if len(evs) != 1 || evs[0].Kind != EvKey || evs[0].Code != c.code {
			t.Fatalf("%s 解析成 %v，期望 keycode %d", c.name, evs, c.code)
		}
	}
}

// TestCtrlCQuits Ctrl-C 必须能退出（raw 模式下 ISIG 是关的）。
func TestCtrlCQuits(t *testing.T) {
	p := &InputParser{}
	evs := feed(p, "\x03")
	if len(evs) != 1 || evs[0].Kind != EvQuit {
		t.Fatalf("Ctrl-C 解析成 %v，期望 EvQuit", evs)
	}
}

// TestTextDoesNotBreakMouse 文字解析不能干扰鼠标序列（回归）。
func TestTextDoesNotBreakMouse(t *testing.T) {
	p := &InputParser{}
	evs := feed(p, "a\x1b[<0;40;12M")
	if len(evs) != 2 {
		t.Fatalf("期望 1 个文字 + 1 个按下，实际 %v", evs)
	}
	if evs[0].Kind != EvText || evs[1].Kind != EvDown {
		t.Fatalf("事件顺序或类型不对：%v", evs)
	}
	if evs[1].Col != 40 || evs[1].Row != 12 {
		t.Fatalf("鼠标坐标解析错误：%v", evs[1])
	}
}

// TestShellQuote 单引号包裹后，设备 shell 不应做任何展开。
func TestShellQuote(t *testing.T) {
	cases := map[string]string{
		"abc":      `'abc'`,
		"it's":     `'it'\''s'`,
		`a"b`:      `'a"b'`,
		"x$y":      `'x$y'`,
		"semi;ctl": `'semi;ctl'`,
	}
	for in, want := range cases {
		if got := shellQuote(in); got != want {
			t.Fatalf("shellQuote(%q) = %s，期望 %s", in, got, want)
		}
	}
}
