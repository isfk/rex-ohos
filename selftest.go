//go:build darwin

package main

// selftest.go —— 自检：用同一套 Kitty 编码画一张已知图案。
//
// 排查"颜色不对"时用它把问题切成两半：图案本身正确 → 协议没问题，
// 锅在帧缩放；图案也错 → 锅在协议或终端渲染。
//
// 用法：rex-ohos testkitty [-fmt 32] [-w 200] [-h 400]

import (
	"flag"
	"fmt"
	"image"
	"image/png"
	"os"
	"time"
)

func cmdTestKitty(args []string) int {
	fs := flag.NewFlagSet("testkitty", flag.ExitOnError)
	format := fs.Int("fmt", 32, "Kitty 图像格式：32=RGBA，24=RGB")
	width := fs.Int("w", 200, "图像宽")
	height := fs.Int("h", 400, "图像高")
	secs := fs.Int("secs", 6, "显示多少秒后退出")
	pattern := fs.String("pattern", "quads", "图案：quads|gradient|bars")
	_ = fs.Parse(args)

	// 先校验再进 raw 模式：负尺寸会在 newImage 里直接 panic，
	// 巨大的尺寸也会一次吃掉几百 MB。
	if *width <= 0 || *height <= 0 {
		fmt.Fprintf(os.Stderr, "❌ 宽高必须为正：%dx%d\n", *width, *height)
		return 1
	}
	if bytes := int64(*width) * int64(*height) * 4; bytes > 64<<20 {
		fmt.Fprintf(os.Stderr, "❌ 尺寸太大：%dx%d = %d 字节（上限 64MiB）\n", *width, *height, bytes)
		return 1
	}
	if *format != 24 && *format != 32 {
		fmt.Fprintf(os.Stderr, "❌ -fmt 只能是 24 或 32，收到 %d\n", *format)
		return 1
	}

	raw, err := enterRawMode(int(os.Stdin.Fd()))
	if err != nil {
		fmt.Fprintf(os.Stderr, "无法切 raw：%v\n", err)
		return 1
	}
	defer raw.Restore()

	out := os.Stdout
	kw := NewKittyWriter(out)
	kw.Format = *format
	if err := kw.EnterAltScreen(); err != nil {
		return 1
	}
	defer kw.LeaveAltScreen()

	img := newImage(*width, *height)
	switch *pattern {
	case "gradient":
		for y := range img.H {
			for x := range img.W {
				p := (y*img.W + x) * 4
				img.Pix[p] = byte(x * 255 / max(1, img.W-1))
				img.Pix[p+1] = byte(y * 255 / max(1, img.H-1))
				img.Pix[p+2] = 128
			}
		}
	case "bars":
		colors := [][3]byte{{255, 0, 0}, {0, 255, 0}, {0, 0, 255}, {255, 255, 255}, {0, 0, 0}, {255, 255, 0}}
		barW := max(1, img.W/len(colors))
		for y := range img.H {
			for x := range img.W {
				c := colors[min(len(colors)-1, x/barW)]
				p := (y*img.W + x) * 4
				img.Pix[p], img.Pix[p+1], img.Pix[p+2] = c[0], c[1], c[2]
			}
		}
	default: // quads
		for y := range img.H {
			for x := range img.W {
				p := (y*img.W + x) * 4
				left, top := x < img.W/2, y < img.H/2
				switch {
				case left && top: // 左上：红
					img.Pix[p] = 255
				case !left && top: // 右上：绿
					img.Pix[p+1] = 255
				case left && !top: // 左下：蓝
					img.Pix[p+2] = 255
				default: // 右下：白
					img.Pix[p], img.Pix[p+1], img.Pix[p+2] = 255, 255, 255
				}
			}
		}
	}

	ws, err := GetWinSize(int(out.Fd()))
	cols, rows := 20, 20
	if err == nil && ws.Col > 0 && ws.Row > 0 {
		cols, rows = int(ws.Col), int(ws.Row)
	}
	if err := kw.Draw(img, 1, 1, cols, rows); err != nil {
		return 1
	}
	time.Sleep(time.Duration(*secs) * time.Second)
	return 0
}

// dumpScaled 把一次缩放结果写成 PNG，方便和源帧逐像素比对。
func dumpScaled(path string, img *Image) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	nrgba := image.NewNRGBA(image.Rect(0, 0, img.W, img.H))
	copy(nrgba.Pix, img.Pix)
	return png.Encode(f, nrgba)
}
