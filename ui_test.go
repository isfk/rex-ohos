package main

// ui_test.go —— 控件树的解析与定位。
//
// 这几个函数是 agent 自动化的地基：坐标算错就是点偏，定位算错就是点错控件。

import (
	"encoding/json"
	"reflect"
	"testing"
)

const sampleLayout = `{
  "attributes": {"type":"root","id":"","text":"","bounds":"[0,0][1256,2760]","bundleName":"com.demo"},
  "children": [
    {"attributes": {"type":"Tabs","id":"main.tabs","text":"","bounds":"[0,137][1256,2760]","clickable":"false"},
     "children": [
       {"attributes": {"type":"Scroll","id":"home.scroll","text":"","bounds":"[0,137][1256,2760]","clickable":"false"},
        "children": [
          {"attributes": {"type":"Button","id":"","text":"测量","bounds":"[933,1986][1144,2126]","clickable":"true"},"children":[]},
          {"attributes": {"type":"Text","id":"","text":"测量结果","bounds":"[112,2023][469,2089]","clickable":"false"},"children":[]},
          {"attributes": {"type":"TextInput","id":"todo.input","text":"","bounds":"[112,637][905,777]","clickable":"true"},"children":[]}
        ]}
     ]}
  ]
}`

func parseSample(t *testing.T) uiNode {
	t.Helper()
	var root uiNode
	if err := json.Unmarshal([]byte(sampleLayout), &root); err != nil {
		t.Fatalf("样例 JSON 解析失败：%v", err)
	}
	return root
}

// TestParseRect bounds 字符串的各种情形。
func TestEscapeCtl(t *testing.T) {
	got := escapeCtl("文本\n\x1b]0;title\x07\u0085\u009b🙂")
	want := "文本\\x0A\\x1B]0;title\\x07\\x85\\x9B🙂"
	if got != want {
		t.Fatalf("escapeCtl = %q，期望 %q", got, want)
	}
}

func TestParseRect(t *testing.T) {
	cases := []struct {
		in   string
		want rect
		ok   bool
	}{
		{"[0,0][100,200]", rect{0, 0, 100, 200}, true},
		{"[-5,10][5,20]", rect{-5, 10, 5, 20}, true},
		{"[ 1 , 2 ][ 3 , 4 ]", rect{}, false}, // 带空格不认，宁可不点也别点错
		{"100,200", rect{}, false},
		{"", rect{}, false},
		{"[abc,0][1,2]", rect{}, false},
	}
	for _, c := range cases {
		got, ok := parseRect(c.in)
		if ok != c.ok || (ok && got != c.want) {
			t.Fatalf("parseRect(%q) = %v,%v，期望 %v,%v", c.in, got, ok, c.want, c.ok)
		}
	}
}

// TestRectCenter 点击坐标取中心。
func TestRectCenter(t *testing.T) {
	r := rect{933, 1986, 1144, 2126}
	x, y := r.center()
	if x != (933+1144)/2 || y != (1986+2126)/2 {
		t.Fatalf("中心 (%d,%d) 不对", x, y)
	}
	if !r.valid() {
		t.Fatal("正常矩形应判定为有效")
	}
	if (rect{100, 100, 100, 200}).valid() {
		t.Fatal("零宽矩形应判定为无效")
	}
}

// TestFindByID 按 id 精确匹配。
func TestFindByID(t *testing.T) {
	root := parseSample(t)
	hits := findNodes(&root, "todo.input", "")
	if len(hits) != 1 {
		t.Fatalf("按 id 应命中 1 个，实际 %d", len(hits))
	}
	if hits[0].Attr.Type != "TextInput" {
		t.Fatalf("命中的是 %q", hits[0].Attr.Type)
	}
}

// TestFindByText 按文本包含匹配，可能命中多个。
func TestFindByText(t *testing.T) {
	root := parseSample(t)
	hits := findNodes(&root, "", "测量")
	if len(hits) != 2 {
		t.Fatalf("“测量”应命中 2 个（按钮 + 文本），实际 %d", len(hits))
	}
	// 第一个应该是可点击的按钮
	if hits[0].Attr.Clickable != "true" {
		t.Fatalf("第一个命中不是按钮：%+v", hits[0].Attr)
	}
}

// TestFindNothing 找不到时返回空，不能返回 nil 之外的奇怪东西。
func TestFindNothing(t *testing.T) {
	root := parseSample(t)
	if hits := findNodes(&root, "", "不存在的文字"); len(hits) != 0 {
		t.Fatalf("应无命中，实际 %d", len(hits))
	}
}

// TestInteresting 过滤规则：有 id / 有文本 / 可点击 才值得展示。
func TestInteresting(t *testing.T) {
	mk := func(id, text, clickable string) uiNode {
		return uiNode{Attr: uiAttr{ID: id, Text: text, Clickable: clickable}}
	}
	if !mk("a", "", "false").interesting() {
		t.Fatal("有 id 应算有趣")
	}
	if !mk("", "文字", "false").interesting() {
		t.Fatal("有文本应算有趣")
	}
	if !mk("", "", "true").interesting() {
		t.Fatal("可点击应算有趣")
	}
	if mk("", "", "false").interesting() {
		t.Fatal("三无节点不该展示")
	}
}

// TestSplitArgs 位置参数写在开关后面或前面都要能用（Go 的 flag 默认做不到）。
func TestSplitArgs(t *testing.T) {
	cases := []struct {
		name string
		in   []string
		flag []string
		pos  []string
	}{
		{"开关在后", []string{"628", "1500", "--dry-run"}, []string{"--dry-run"}, []string{"628", "1500"}},
		{"开关在前", []string{"--dry-run", "628", "1500"}, []string{"--dry-run"}, []string{"628", "1500"}},
		{"带值的开关", []string{"--id", "todo.input", "--dry-run"}, []string{"--id", "todo.input", "--dry-run"}, nil},
		{"等号形式", []string{"--id=todo.input", "extra"}, []string{"--id=todo.input"}, []string{"extra"}},
		{"纯文本", []string{"hello", "world"}, nil, []string{"hello", "world"}},
		{"单个横杠算位置参数", []string{"-"}, nil, []string{"-"}},
		{"swipe 的 -d 带值", []string{"up", "-d", "200"}, []string{"-d", "200"}, []string{"up"}},
		{"launch 的 -a 带值", []string{"com.demo", "-a", "Entry"}, []string{"-a", "Entry"}, []string{"com.demo"}},
		{"wait 的 -timeout 带值", []string{"-timeout", "5s"}, []string{"-timeout", "5s"}, nil},
		{"双横杠后面全是位置参数", []string{"--", "-hello", "-world"}, nil, []string{"-hello", "-world"}},
	}
	for _, c := range cases {
		flags, pos := splitArgs(c.in)
		if !reflect.DeepEqual(flags, c.flag) || !reflect.DeepEqual(pos, c.pos) {
			t.Fatalf("%s: splitArgs(%v) = %v / %v，期望 %v / %v",
				c.name, c.in, flags, pos, c.flag, c.pos)
		}
	}
}
