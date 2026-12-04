package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestFailedTouchCommandsDoNotCommitPosition(t *testing.T) {
	d := &Device{HDCPath: "/no/such/hdc"}
	if err := d.TouchDown(10, 20); err == nil {
		t.Fatal("TouchDown 应返回启动错误")
	}
	if x, y := d.LastTouch(); x != 0 || y != 0 {
		t.Fatalf("失败的 down 更新了坐标：(%d,%d)", x, y)
	}
	d.TouchMove(30, 40)
	d.waitMoves()
	if err := d.TouchUp(50, 60); err == nil {
		t.Fatal("TouchUp 应返回启动错误")
	}
	if x, y := d.LastTouch(); x != 0 || y != 0 {
		t.Fatalf("失败的触摸命令更新了坐标：(%d,%d)", x, y)
	}
}

func TestRedactCommandText(t *testing.T) {
	var log bytes.Buffer
	d := &Device{DryRun: true, Log: &log}
	_ = d.send("uinput -K -t 'hello'")
	_ = d.send("uitest uiInput text '中文🙂'")
	out := log.String()
	if strings.Contains(out, "hello") || strings.Contains(out, "中文") || strings.Contains(out, "🙂") {
		t.Fatalf("日志泄漏输入原文：%q", out)
	}
	if !strings.Contains(out, "<5 字>") || !strings.Contains(out, "<3 字>") {
		t.Fatalf("日志未记录字符长度：%q", out)
	}
}
