package main

// text_test.go —— 文字要按字符类型分流到两条设备通道，且顺序不能乱。
//
//	ASCII  → uinput -K -t        （快，约 80ms）
//	非 ASCII → uitest uiInput text （慢，约 950ms，但能吃中文）

import (
	"bytes"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestTextCommandsSplitByKind(t *testing.T) {
	got := textCommands("abc中文def")
	want := []string{
		"uinput -K -t 'abc'",
		"uitest uiInput text '中文'",
		"uinput -K -t 'def'",
	}
	if len(got) != len(want) {
		t.Fatalf("得到 %d 条命令，期望 %d 条：%v", len(got), len(want), got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("第 %d 条命令是 %q，期望 %q（整体 %v）", i, got[i], want[i], got)
		}
	}
}

// TestTextCommandsOnlyASCII 纯 ASCII 只应该产生一条命令（攒批的意义所在）。
func TestTextCommandsOnlyASCII(t *testing.T) {
	got := textCommands("hello world")
	if len(got) != 1 || got[0] != "uinput -K -t 'hello world'" {
		t.Fatalf("纯 ASCII 应合并成一条，实际 %v", got)
	}
}

// TestTextCommandsQuoting 特殊字符必须被单引号保护住，不能变成 shell 语法。
func TestTextCommandsQuoting(t *testing.T) {
	got := textCommands(`it's $HOME; rm -rf /`)
	if len(got) != 1 {
		t.Fatalf("应只有一条命令，实际 %v", got)
	}
	// 内嵌单引号必须转义成 '\''
	if !strings.Contains(got[0], `'\''`) {
		t.Fatalf("单引号没有转义：%q", got[0])
	}
	// 危险字符必须整体落在单引号里
	if !strings.HasPrefix(got[0], "uinput -K -t '") || !strings.HasSuffix(got[0], "'") {
		t.Fatalf("命令没有被单引号整体包裹：%q", got[0])
	}
}

// TestTextCommandsLongASCII 长文本要切段，每段不超过 128 字节。
func TestTextCommandsLongASCII(t *testing.T) {
	long := strings.Repeat("a", 300)
	got := textCommands(long)
	if len(got) != 3 {
		t.Fatalf("300 字符应切成 3 段，实际 %d 段", len(got))
	}
	var back strings.Builder
	for _, c := range got {
		body := strings.TrimSuffix(strings.TrimPrefix(c, "uinput -K -t '"), "'")
		if len(body) > 128 {
			t.Fatalf("单段 %d 字节，超过 128", len(body))
		}
		back.WriteString(body)
	}
	if back.String() != long {
		t.Fatal("切段后拼回来和原文不一致")
	}
}

// TestTextCommandsChineseNoSplitRune 中文切段不能把字符切成两半。
func TestTextCommandsChineseNoSplitRune(t *testing.T) {
	long := strings.Repeat("中", 400) // 1200 字节
	got := textCommands(long)
	if len(got) < 2 {
		t.Fatalf("1200 字节的中文应该被切段，实际 %d 段", len(got))
	}
	var back strings.Builder
	for _, c := range got {
		body := strings.TrimSuffix(strings.TrimPrefix(c, "uitest uiInput text '"), "'")
		if !strings.HasPrefix(body, "中") {
			t.Fatalf("切段把字符切坏了：%q", body)
		}
		back.WriteString(body)
	}
	if back.String() != long {
		t.Fatal("中文切段后拼回来和原文不一致")
	}
}

// syncBuf 是并发安全的日志收集器：textWorker 在另一个协程里写。
type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuf) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func TestDrainTextWaitsForInFlightItem(t *testing.T) {
	m := &mirror{textCh: make(chan textItem, 1)}
	started := make(chan struct{})
	release := make(chan struct{})
	m.textCh <- textItem{}
	m.textInFlight.v.Add(1)
	go func() {
		for range m.textCh {
			close(started)
			<-release
			m.textInFlight.v.Add(-1)
		}
	}()
	<-started
	done := make(chan struct{})
	go func() { m.drainText(time.Second); close(done) }()
	select {
	case <-done:
		t.Fatal("队列已空但发送仍在途时 drainText 提前返回")
	case <-time.After(40 * time.Millisecond):
	}
	close(release)
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("发送完成后 drainText 没有返回")
	}
}

// TestTextBatchingFlushes 连打几个字符后必须真的下发。
//
// 回归：定时器曾经用 Reset 复用旧闭包，而闭包捕获的是旧代际号，
// 触发时 `gen != textGen` 直接 return，文字永久卡在缓冲区。
func TestTextBatchingFlushes(t *testing.T) {
	var buf syncBuf
	m := &mirror{dev: &Device{DryRun: true, Log: &buf}}
	m.textCh = make(chan textItem, 8)
	go m.textWorker()

	m.queueText("a")
	m.queueText("b")
	m.queueText("c")

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if strings.Contains(buf.String(), "<3 字>") {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("连打三个字符后文字没有下发，日志内容：%q", buf.String())
}

// TestTextThenKeyOrder 按键必须排在它前面那批文字之后。
func TestTextThenKeyOrder(t *testing.T) {
	var buf syncBuf
	m := &mirror{dev: &Device{DryRun: true, Log: &buf}}
	m.textCh = make(chan textItem, 8)
	go m.textWorker()

	m.queueText("hi")
	m.sendKey(2054) // Enter
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if strings.Contains(buf.String(), "2054") {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	out := buf.String()
	iText := strings.Index(out, "<2 字>")
	iKey := strings.Index(out, "2054")
	if iText < 0 || iKey < 0 || iText > iKey {
		t.Fatalf("顺序不对，日志：%q", out)
	}
}
