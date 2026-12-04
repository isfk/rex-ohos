package main

// scale.go —— 把模拟器帧缩放成适合窗格的尺寸。
//
// 缩小用盒式滤波（area average），放大用双线性。输出 RGB888，丢掉 alpha，
// 因为 Kitty 图形协议用 f=24 比 f=32 少传 25% 的数据，而模拟器帧的 alpha
// 恒为 0xff。

import (
	"errors"
	"math"
	"runtime"
	"sync"
)

// Image 是一张 RGBA8888 位图。
//
// 内部统一用 RGBA，因为验证下来 Kitty 的 f=24（RGB）在 Rex 里会被当成
// 32 位数据读，导致每像素错位一个字节、画面出现彩虹斜纹。改成 f=32 后
// 就正常了，所以这里直接按 4 字节存，必要时再降成 RGB 送出去。
type Image struct {
	W, H int
	Pix  []byte // len == W*H*4
}

func newImage(w, h int) *Image {
	img := &Image{W: w, H: h, Pix: make([]byte, w*h*4)}
	for i := 3; i < len(img.Pix); i += 4 {
		img.Pix[i] = 0xff
	}
	return img
}

// span 描述目标行/列覆盖的源区间 [start, end)，用 16.16 定点表示。
type span struct {
	start, end int64
}

func makeSpans(dst, src int) []span {
	out := make([]span, dst)
	ratio := (int64(src) << 16) / int64(dst)
	for i := 0; i < dst; i++ {
		out[i] = span{start: int64(i) * ratio, end: int64(i+1) * ratio}
	}
	return out
}

// Scale 把 src（RGBA8888，宽 sw 高 sh）缩放到 dst（已分配好尺寸）。
func Scale(src []byte, sw, sh int, dst *Image) error {
	if sw <= 0 || sh <= 0 {
		return errors.New("源尺寸非法")
	}
	if len(src) < sw*sh*4 {
		return errors.New("源数据长度不足")
	}
	xs := makeSpans(dst.W, sw)
	ys := makeSpans(dst.H, sh)
	downscale := dst.W < sw

	if downscale {
		parallelBoxScale(src, sw, xs, ys, dst)
	} else {
		bilinearScale(src, sw, sh, xs, ys, dst)
	}
	return nil
}

// parallelBoxScale 按目标行切片并行做盒式缩放。
//
// 缩小是纯 CPU 的，单线程在这台机器上要 6.4ms，是大窗格高帧率的主要瓶颈。
func parallelBoxScale(src []byte, sw int, xs, ys []span, dst *Image) {
	workers := min(runtime.GOMAXPROCS(0), dst.H)
	if workers <= 1 || dst.H < 32 {
		boxScaleRows(src, sw, xs, ys, dst, 0, dst.H)
		return
	}
	// 预先算好每列的真实采样区间，所有 worker 共用
	x0, x1 := sourceSpans(xs, sw)

	var wg sync.WaitGroup
	chunk := (dst.H + workers - 1) / workers
	for w := 0; w < workers; w++ {
		lo := w * chunk
		hi := min(lo+chunk, dst.H)
		if lo >= hi {
			break
		}
		wg.Add(1)
		go func(lo, hi int) {
			defer wg.Done()
			boxScaleRowsWith(src, sw, x0, x1, ys, dst, lo, hi)
		}(lo, hi)
	}
	wg.Wait()
}

// sourceSpans 把 16.16 定点的目标区间换成实际的源像素区间，并夹紧边界。
func sourceSpans(xs []span, sw int) (x0, x1 []int) {
	const fixed = 1 << 16
	x0 = make([]int, len(xs))
	x1 = make([]int, len(xs))
	for dx := range xs {
		x0[dx] = int(xs[dx].start >> 16)
		x1[dx] = int((xs[dx].end + fixed - 1) >> 16)
		if x1[dx] > sw {
			x1[dx] = sw
		}
		if x1[dx] <= x0[dx] {
			x1[dx] = min(x0[dx]+1, sw)
		}
	}
	return x0, x1
}

// boxScaleRows 是单线程整幅缩放，供小图或单核场景使用。
func boxScaleRows(src []byte, sw int, xs, ys []span, dst *Image, lo, hi int) {
	x0, x1 := sourceSpans(xs, sw)
	boxScaleRowsWith(src, sw, x0, x1, ys, dst, lo, hi)
}

// boxScaleRowsWith 处理目标图的 [lo, hi) 行。
//
// 注意：除数必须用"实际参与求和的样本个数"，不能用比例取整出来的值。
// 否则算出的均值可能超过 255，byte() 一回绕，画面就变成彩虹斜纹。
func boxScaleRowsWith(src []byte, sw int, x0, x1 []int, ys []span, dst *Image, lo, hi int) {
	const fixed = 1 << 16
	sh := len(src) / 4 / sw
	rowAcc := make([]int64, dst.W*3)

	for dy := lo; dy < hi; dy++ {
		clear(rowAcc)
		sy0 := int(ys[dy].start >> 16)
		sy1 := int((ys[dy].end + fixed - 1) >> 16)
		if sy1 > sh {
			sy1 = sh
		}
		if sy1 <= sy0 {
			sy1 = min(sy0+1, sh)
		}
		for sy := sy0; sy < sy1; sy++ {
			base := sy * sw * 4
			for dx := range dst.W {
				var r, g, b int64
				for sx := x0[dx]; sx < x1[dx]; sx++ {
					p := base + sx*4
					r += int64(src[p])
					g += int64(src[p+1])
					b += int64(src[p+2])
				}
				rowAcc[dx*3] += r
				rowAcc[dx*3+1] += g
				rowAcc[dx*3+2] += b
			}
		}
		rows := int64(sy1 - sy0)
		out := dst.Pix[dy*dst.W*4:]
		for dx := range dst.W {
			n := rows * int64(x1[dx]-x0[dx])
			if n < 1 {
				n = 1
			}
			out[dx*4] = byte(rowAcc[dx*3] / n)
			out[dx*4+1] = byte(rowAcc[dx*3+1] / n)
			out[dx*4+2] = byte(rowAcc[dx*3+2] / n)
		}
	}
}

// clamp01 把权重夹在 [0,1]，避免越界外推。
func clamp01(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}

// bilinearScale 做双线性放大。
func bilinearScale(src []byte, sw, sh int, xs, ys []span, dst *Image) {
	for dy := range dst.H {
		// 先把连续采样坐标夹进 [0, sh-1]，再算权重。否则最后一行/列的
		// fy 会大于 1，等于向源图外面做线性外推，边缘颜色会异常。
		syf := math.Min(math.Max(float64(ys[dy].start)/65536.0, 0), float64(sh-1))
		sy := int(syf)
		if sy > sh-2 {
			sy = max(sh-2, 0)
		}
		fy := clamp01(syf - float64(sy))
		row0 := sy * sw * 4
		row1 := min(sy+1, sh-1) * sw * 4
		out := dst.Pix[dy*dst.W*4:]
		for dx := range dst.W {
			sxf := math.Min(math.Max(float64(xs[dx].start)/65536.0, 0), float64(sw-1))
			sx := int(sxf)
			if sx > sw-2 {
				sx = max(sw-2, 0)
			}
			fx := clamp01(sxf - float64(sx))
			sx1 := min(sx+1, sw-1)
			for c := range 3 {
				p00 := float64(src[row0+sx*4+c])
				p10 := float64(src[row0+sx1*4+c])
				p01 := float64(src[row1+sx*4+c])
				p11 := float64(src[row1+sx1*4+c])
				v := p00*(1-fx)*(1-fy) + p10*fx*(1-fy) + p01*(1-fx)*fy + p11*fx*fy
				out[dx*4+c] = byte(v + 0.5)
			}
		}
	}
}
