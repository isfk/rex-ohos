package main

// scale_test.go —— 回归测试：缩放的均值不能超过 255，否则 byte() 回绕出彩虹。

import "testing"

// solid 造一张纯色 RGBA 源图。
func solid(w, h int, r, g, b, a byte) []byte {
	pix := make([]byte, w*h*4)
	for i := 0; i < len(pix); i += 4 {
		pix[i], pix[i+1], pix[i+2], pix[i+3] = r, g, b, a
	}
	return pix
}

// expectUniform 检查整张目标图都在期望颜色附近。
func expectUniform(t *testing.T, img *Image, r, g, b byte, tol int) {
	t.Helper()
	for y := 0; y < img.H; y++ {
		for x := 0; x < img.W; x++ {
			p := (y*img.W + x) * 4
			for c, want := range []byte{r, g, b} {
				got := int(img.Pix[p+c])
				if d := got - int(want); d > tol || d < -tol {
					t.Fatalf("像素(%d,%d) 通道 %d = %d，期望 %d±%d", x, y, c, got, want, tol)
				}
			}
		}
	}
}

// TestScaleSolidDown 纯色缩小后必须还是同一个颜色——溢出会在这里暴露。
func TestScaleSolidDown(t *testing.T) {
	const sw, sh = 900, 1978
	src := solid(sw, sh, 0x29, 0x79, 0xc0, 0xff)
	for _, tc := range []struct{ w, h int }{
		{160, 351},  // 常见窗格尺寸
		{45, 99},    // 极端小
		{899, 1977}, // 几乎 1:1
		{1, 1},
	} {
		img := newImage(tc.w, tc.h)
		if err := Scale(src, sw, sh, img); err != nil {
			t.Fatalf("%dx%d: %v", tc.w, tc.h, err)
		}
		expectUniform(t, img, 0x29, 0x79, 0xc0, 2)
	}
}

// TestScaleGradientNoWrap 渐变缩小后不能出现通道回绕。
func TestScaleGradientNoWrap(t *testing.T) {
	const sw, sh = 900, 1978
	src := make([]byte, sw*sh*4)
	for y := 0; y < sh; y++ {
		for x := 0; x < sw; x++ {
			p := (y*sw + x) * 4
			src[p] = byte(x * 255 / (sw - 1))
			src[p+1] = byte(y * 255 / (sh - 1))
			src[p+2] = 200
			src[p+3] = 0xff
		}
	}
	img := newImage(160, 351)
	if err := Scale(src, sw, sh, img); err != nil {
		t.Fatal(err)
	}
	// 左上暗、右下亮，单独看某一点没意义，但绝不允许某个通道在相邻像素间跳 200 以上
	for y := 1; y < img.H; y++ {
		for x := 1; x < img.W; x++ {
			p := (y*img.W + x) * 4
			q := ((y-1)*img.W + x) * 4
			for c := 0; c < 3; c++ {
				if d := int(img.Pix[p+c]) - int(img.Pix[q+c]); d > 120 || d < -120 {
					t.Fatalf("通道 %d 在 (%d,%d) 跳变 %d，像是回绕", c, x, y, d)
				}
			}
		}
	}
}

// TestScaleAlphaOpaque 新图 alpha 必须是不透明的，否则图像会变黑或透。
func TestScaleAlphaOpaque(t *testing.T) {
	img := newImage(8, 8)
	for i := 3; i < len(img.Pix); i += 4 {
		if img.Pix[i] != 0xff {
			t.Fatalf("偏移 %d 的 alpha = %d，应为 255", i, img.Pix[i])
		}
	}
}

// TestBilinearNoExtrapolation 放大时不能向源图外面做外推。
//
// 回归：早先把采样索引夹到最后一行/列后仍用原始小数部分算权重，
// fy/fx 可能大于 1，等于线性外推到图像之外，边缘颜色会异常。
func TestBilinearNoExtrapolation(t *testing.T) {
	// 2×2：左上 0，其余 200
	src := make([]byte, 2*2*4)
	for i := 0; i < len(src); i += 4 {
		src[i], src[i+1], src[i+2], src[i+3] = 200, 200, 200, 255
	}
	src[0], src[1], src[2] = 0, 0, 0 // 左上角黑

	img := newImage(8, 8)
	if err := Scale(src, 2, 2, img); err != nil {
		t.Fatal(err)
	}
	for y := 0; y < img.H; y++ {
		for x := 0; x < img.W; x++ {
			p := (y*img.W + x) * 4
			for c := 0; c < 3; c++ {
				v := int(img.Pix[p+c])
				if v < 0 || v > 200 {
					t.Fatalf("像素(%d,%d) 通道%d = %d，超出源图取值范围 [0,200]（外推了）", x, y, c, v)
				}
			}
		}
	}
	// 左上角应该还是黑的，右下角还是 200
	if img.Pix[0] > 10 {
		t.Fatalf("左上角应接近 0，实际 %d", img.Pix[0])
	}
	last := (7*img.W + 7) * 4
	if img.Pix[last] != 200 {
		t.Fatalf("右下角应为 200，实际 %d", img.Pix[last])
	}
}
