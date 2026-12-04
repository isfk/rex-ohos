package main

// gesture_test.go —— 手势必须严格配对。
//
// 这里锁的是一个真实 bug：抬手时又补发了一次"点击"，导致模拟器收到
// 「一个没松手的手势 + 一次额外点击」，底部上滑的浏览器动画会播两遍。

import "testing"

type fakeTouch struct {
	events []string
}

func (f *fakeTouch) TouchDown(x, y int) error { f.events = append(f.events, "down"); return nil }
func (f *fakeTouch) TouchMove(x, y int)       { f.events = append(f.events, "move") }
func (f *fakeTouch) TouchUp(x, y int) error   { f.events = append(f.events, "up"); return nil }

func (f *fakeTouch) String() string {
	out := ""
	for i, e := range f.events {
		if i > 0 {
			out += ","
		}
		out += e
	}
	return out
}

func sameSeq(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// TestGestureTapIsOneDownOneUp 单击只能产生一对 down/up。
func TestGestureTapIsOneDownOneUp(t *testing.T) {
	m := &mirror{}
	f := &fakeTouch{}
	m.applyGesture(f, Event{Kind: EvDown, Btn: 0}, 10, 10)
	m.applyGesture(f, Event{Kind: EvUp, Btn: 0}, 10, 10)

	want := []string{"down", "up"}
	if !sameSeq(f.events, want) {
		t.Fatalf("单击产生了 %s，期望 %v", f, want)
	}
}

// TestGestureDragNoExtraTap 拖动结尾不能多出一次 down —— 这正是动画播两遍的原因。
func TestGestureDragNoExtraTap(t *testing.T) {
	m := &mirror{}
	f := &fakeTouch{}
	m.applyGesture(f, Event{Kind: EvDown, Btn: 0}, 10, 10)
	m.applyGesture(f, Event{Kind: EvMove, Btn: 0}, 10, 20)
	m.applyGesture(f, Event{Kind: EvMove, Btn: 0}, 10, 30)
	m.applyGesture(f, Event{Kind: EvUp, Btn: 0}, 10, 30)

	want := []string{"down", "move", "move", "up"}
	if !sameSeq(f.events, want) {
		t.Fatalf("拖动产生了 %s，期望 %v（多出 down 就会让动画播两遍）", f, want)
	}
	downs, ups := 0, 0
	for _, e := range f.events {
		switch e {
		case "down":
			downs++
		case "up":
			ups++
		}
	}
	if downs != ups {
		t.Fatalf("down %d 次、up %d 次，手指没配对（会一直按着不放）", downs, ups)
	}
}

// TestGestureIgnoresUnpaired 没有按下的 move / up 不能凭空造出手势。
func TestGestureIgnoresUnpaired(t *testing.T) {
	m := &mirror{}
	f := &fakeTouch{}
	m.applyGesture(f, Event{Kind: EvMove, Btn: 0}, 5, 5)
	m.applyGesture(f, Event{Kind: EvUp, Btn: 0}, 5, 5)
	if len(f.events) != 0 {
		t.Fatalf("无配对的移动/抬起产生了 %s，期望什么都不做", f)
	}
}

// TestGestureIgnoresNonLeftButton 右键中键不当作触摸。
func TestGestureIgnoresNonLeftButton(t *testing.T) {
	m := &mirror{}
	f := &fakeTouch{}
	m.applyGesture(f, Event{Kind: EvDown, Btn: 2}, 1, 1)
	m.applyGesture(f, Event{Kind: EvUp, Btn: 2}, 1, 1)
	if len(f.events) != 0 {
		t.Fatalf("右键产生了 %s，期望忽略", f)
	}
}

// TestGestureRecoversFromMissedUp 漏掉 up 时，下一次按下要先补一次抬起，
// 否则会变成两根手指同时按屏幕。
func TestGestureRecoversFromMissedUp(t *testing.T) {
	m := &mirror{}
	f := &fakeTouch{}
	m.applyGesture(f, Event{Kind: EvDown, Btn: 0}, 1, 1)
	m.applyGesture(f, Event{Kind: EvDown, Btn: 0}, 2, 2) // 没收到 up
	m.applyGesture(f, Event{Kind: EvUp, Btn: 0}, 2, 2)

	want := []string{"down", "up", "down", "up"}
	if !sameSeq(f.events, want) {
		t.Fatalf("漏 up 后产生了 %s，期望 %v", f, want)
	}
}

// TestToDeviceClampsOutOfBounds 手势进行中越界要夹到边缘。
//
// 这是为了让 down/move/up 严格配对：拖出图像后再松手，如果 up 被当成
// 越界丢掉，模拟器那边的手指就永远按着了。
func TestToDeviceClampsOutOfBounds(t *testing.T) {
	m := &mirror{}
	// 图像在窗格里的显示区域是 x∈[100,300) y∈[50,450)，源流 900×1978，
	// 设备 1256×2760。换算全程只用这一份快照。
	m.imap.Store(&inputMap{
		pixelMouse: true,
		imgOffX:    100,
		imgOffY:    50,
		dispW:      200,
		dispH:      400,
		srcW:       900,
		srcH:       1978,
		realW:      1256,
		realH:      2760,
	})

	// 左侧越界：夹到 px=0，于是流坐标与设备坐标都归零
	rx, _, ok := m.toDevice(10, 100, true)
	if !ok || rx != 0 {
		t.Fatalf("左侧越界夹边失败：rx=%d ok=%v", rx, ok)
	}

	// 右侧越界：夹到最右像素，设备坐标应接近屏宽但不超过
	rx, _, ok = m.toDevice(9999, 100, true)
	if !ok || rx <= 0 || rx >= 1256 {
		t.Fatalf("右侧越界夹边失败：rx=%d ok=%v（应在 0..1256 之间）", rx, ok)
	}

	// 不夹边时必须老老实实返回 false
	if _, _, ok := m.toDevice(10, 100, false); ok {
		t.Fatal("不夹边时应判越界")
	}
}
