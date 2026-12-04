package main

// action_test.go —— 滑动几何与按键映射。
//
// 滑动算错就是滑出屏幕或滑错方向，这两个都是"一跑就废"的错误，
// 所以起止点在纯函数里算，方便锁住。

import "testing"

// TestSwipePointsDirections 四个方向的起止点。
func TestSwipePointsDirections(t *testing.T) {
	const w, h = 1256, 2760
	cases := []struct {
		dir            string
		x1, y1, x2, y2 int
	}{
		// 手指上滑 → 起点在下方
		{"up", 628, 2760/2 + 300, 628, 2760/2 - 300},
		{"down", 628, 2760/2 - 300, 628, 2760/2 + 300},
		{"left", 628 + 300, 1380, 628 - 300, 1380},
		{"right", 628 - 300, 1380, 628 + 300, 1380},
	}
	for _, c := range cases {
		x1, y1, x2, y2, err := swipePoints(w, h, c.dir, 600, w/2, h/2)
		if err != nil {
			t.Fatalf("%s: %v", c.dir, err)
		}
		if x1 != c.x1 || y1 != c.y1 || x2 != c.x2 || y2 != c.y2 {
			t.Fatalf("%s: 得到 (%d,%d)→(%d,%d)，期望 (%d,%d)→(%d,%d)",
				c.dir, x1, y1, x2, y2, c.x1, c.y1, c.x2, c.y2)
		}
	}
}

// TestSwipePointsInvalidDir 方向写错要报错，不能默默滑一下。
func TestSwipePointsInvalidDir(t *testing.T) {
	if _, _, _, _, err := swipePoints(1000, 2000, "sideways", 100, 500, 1000); err == nil {
		t.Fatal("非法方向应报错")
	}
}

// TestSwipePointsOutOfScreen 距离太大导致越界要报错，不能滑出屏幕。
func TestSwipePointsOutOfScreen(t *testing.T) {
	if _, _, _, _, err := swipePoints(1000, 2000, "up", 5000, 500, 1000); err == nil {
		t.Fatal("越界应报错")
	}
}

// TestSwipePointsBadInput 分辨率和距离的兜底。
func TestSwipePointsBadInput(t *testing.T) {
	if _, _, _, _, err := swipePoints(0, 0, "up", 100, 0, 0); err == nil {
		t.Fatal("分辨率非法应报错")
	}
	if _, _, _, _, err := swipePoints(1000, 2000, "up", 0, 500, 1000); err == nil {
		t.Fatal("距离为 0 应报错")
	}
}

// TestKeyCodes 常用按键的映射要跟 SDK 里的一致。
func TestKeyCodes(t *testing.T) {
	want := map[string]int{
		"back":  2,
		"home":  1,
		"power": 18,
		"enter": 2054,
		"del":   2055,
		"tab":   2049,
		"up":    2012,
		"down":  2013,
	}
	for name, code := range want {
		got, ok := keyCodes[name]
		if !ok {
			t.Fatalf("缺少按键 %q", name)
		}
		if got != code {
			t.Fatalf("按键 %q = %d，期望 %d", name, got, code)
		}
	}
}

// TestKeyCodesAliases 别名要指向同一个键。
func TestKeyCodesAliases(t *testing.T) {
	if keyCodes["del"] != keyCodes["delete"] {
		t.Fatal("del 与 delete 应等价")
	}
}
