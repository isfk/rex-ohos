package main

// fit_test.go —— 等比铺满的数学不能出错，错了就是"画面被拉伸"。

import (
	"math"
	"testing"
)

// TestFitCellsKeepsAspect 各种窗格下，图像像素的比例都要贴近源图比例。
func TestFitCellsKeepsAspect(t *testing.T) {
	const srcW, srcH = 900, 1978 // Pura 90 Pro 的流分辨率
	cases := []struct {
		cols, rows, cw, ch int
	}{
		{260, 31, 14, 32}, // 实测的那块窗格
		{66, 53, 14, 32},
		{80, 24, 8, 16},
		{186, 28, 14, 32},
		{40, 10, 14, 32}, // 极扁
		{20, 60, 14, 32}, // 极窄
	}
	for _, c := range cases {
		ncols, nrows := fitCells(c.cols, c.rows, c.cw, c.ch, srcW, srcH)
		if ncols > c.cols || nrows > c.rows {
			t.Fatalf("%+v: 算出 %dx%d 格，超出窗格", c, ncols, nrows)
		}
		gotW, gotH := ncols*c.cw, nrows*c.ch
		gotAspect := float64(gotW) / float64(gotH)
		wantAspect := float64(srcW) / float64(srcH)
		// 取整会让比例差一点点，5% 以内算正常
		if math.Abs(gotAspect-wantAspect)/wantAspect > 0.05 {
			t.Fatalf("%+v: 图像 %dx%d 比例 %.3f，源图比例 %.3f，差太多（会被拉伸）",
				c, gotW, gotH, gotAspect, wantAspect)
		}
	}
}

// TestFitCellsWrongCellDistorts 反证：格子尺寸搞错，比例就跑掉。
// 这条测试说明为什么必须从 Rex 取真实值，而不是信 CSI 16t 的 8x16。
func TestFitCellsWrongCellDistorts(t *testing.T) {
	ncols, nrows := fitCells(66, 53, 8, 16, 900, 1978)
	gotW, gotH := ncols*8, nrows*16
	// 用 8x16 算出的图像，交给真实 14x32 的格子去画
	realAspect := float64(ncols*14) / float64(nrows*32)
	imgAspect := float64(gotW) / float64(gotH)
	if realAspect >= imgAspect {
		t.Fatalf("预期真实格子会把图拉高，实际没有：真实 %.3f vs 图 %.3f", realAspect, imgAspect)
	}
}
