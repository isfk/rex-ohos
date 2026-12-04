//go:build darwin

package main

// cellsize.go —— 向终端查询一个字符格子有多少像素。
//
// 有些终端（比如 Rex）不填 TIOCGWINSZ 的 Xpixel/Ypixel，让像素尺寸永远是 0。
// 但它们是肯回答 CSI 查询的：
//
//	CSI 16 t  →  CSI 6 ; 高 ; 宽 t     一格多少像素
//	CSI 14 t  →  CSI 4 ; 高 ; 宽 t     文本区多少像素
//
// 拿到格子像素尺寸有两个好处：图片能被缩放到"整格"，鼠标坐标也能在像素
// 和格子之间精确换算。

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// queryCellSize 问终端要格子像素尺寸，问不到就返回 ok=false。
func queryCellSize(fd int) (cw, ch int, ok bool) {
	if err := syscall.SetNonblock(fd, true); err != nil {
		return 0, 0, false
	}
	defer syscall.SetNonblock(fd, false)

	if _, err := os.Stdout.WriteString("\x1b[16t"); err != nil {
		return 0, 0, false
	}

	var buf []byte
	deadline := time.Now().Add(400 * time.Millisecond)
	tmp := make([]byte, 256)
	for time.Now().Before(deadline) {
		n, err := os.Stdin.Read(tmp)
		if n > 0 {
			buf = append(buf, tmp[:n]...)
			if w, h, got := parseCellSizeReply(buf); got {
				return w, h, true
			}
		}
		if err != nil {
			// EAGAIN 是正常的：没数据就再等一会儿
			time.Sleep(10 * time.Millisecond)
		}
	}
	return 0, 0, false
}

// parseCellSizeReply 从含 CSI 6 ; 高 ; 宽 t 的缓冲区里取出格子尺寸。
func parseCellSizeReply(buf []byte) (cw, ch int, ok bool) {
	s := string(buf)
	i := strings.Index(s, "\x1b[6;")
	if i < 0 {
		return 0, 0, false
	}
	rest := s[i+len("\x1b[6;"):]
	end := strings.IndexByte(rest, 't')
	if end < 0 {
		return 0, 0, false
	}
	parts := strings.Split(rest[:end], ";")
	if len(parts) != 2 {
		return 0, 0, false
	}
	h, err1 := strconv.Atoi(parts[0])
	w, err2 := strconv.Atoi(parts[1])
	if err1 != nil || err2 != nil || w <= 0 || h <= 0 {
		return 0, 0, false
	}
	return w, h, true
}

// cellSizeFromWinsize 从 TIOCGWINSZ 取格子像素尺寸；取不到返回 0。
func cellSizeFromWinsize() (cw, ch int, source string) {
	ws, err := GetWinSize(int(os.Stdout.Fd()))
	if err != nil {
		return 0, 0, ""
	}
	if ws.Col > 0 && ws.Row > 0 && ws.Xpixel > 0 && ws.Ypixel > 0 {
		w, h := int(ws.Xpixel)/int(ws.Col), int(ws.Ypixel)/int(ws.Row)
		if w > 0 && h > 0 {
			return w, h, "TIOCGWINSZ"
		}
	}
	return 0, 0, ""
}

// rexGeometry 直接问 Rex 要真实的格子像素尺寸和鼠标模式。
//
// 为什么要绕这一圈：Rex 的 TIOCGWINSZ 把 xpixel/ypixel 填成 0，而
// CSI 16 t 回的是"点"不是像素（实测 8x16，真实是 14x32，两者比例还不一致）。
// 拿错就会同时踩两个坑：图片被终端二次拉伸变形、像素鼠标坐标全部越界被丢。
//
// REX_BLOCK / REX_BIN_DIR 是 Rex 在每个窗格里都会设好的环境变量。
func rexGeometry() (cw, ch int, pixelMouse, ok bool) {
	blockID := os.Getenv("REX_BLOCK")
	if blockID == "" {
		return 0, 0, false, false
	}
	rexBin := "rex"
	if dir := os.Getenv("REX_BIN_DIR"); dir != "" {
		if p := dir + "/rex"; fileExists(p) {
			rexBin = p
		}
	}

	if out, err := rexCall(rexBin, blockID, "size"); err == nil {
		var v struct {
			CellWidthPx  int `json:"cell_width_px"`
			CellHeightPx int `json:"cell_height_px"`
		}
		if json.Unmarshal(out, &v) == nil && v.CellWidthPx > 0 && v.CellHeightPx > 0 {
			cw, ch, ok = v.CellWidthPx, v.CellHeightPx, true
		}
	}

	if out, err := rexCall(rexBin, blockID, "modes"); err == nil {
		var v struct {
			Modes []struct {
				Number int  `json:"number"`
				Set    bool `json:"set"`
			} `json:"modes"`
		}
		if json.Unmarshal(out, &v) == nil {
			for _, m := range v.Modes {
				if m.Number == 1016 && m.Set {
					pixelMouse = true
				}
			}
		}
	}
	return cw, ch, pixelMouse, ok
}

func rexCall(rexBin, blockID, method string) ([]byte, error) {
	// 必须带 context：WaitDelay 对"没退出又没 context"的进程不设期限，
	// Rex 一卡住，启动探测或 watcher 就会永久停在这一步。
	ctx, cancel := context.WithTimeout(context.Background(), rexCallTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, rexBin, "block", "call", "-b", blockID, method)
	cmd.WaitDelay = 2 * time.Second
	return cmd.Output()
}

// rexCallTimeout 是单次 Rex 查询的上限。
const rexCallTimeout = 5 * time.Second

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}
