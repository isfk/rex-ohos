# rex-ohos

把 **HarmonyOS 模拟器**搬进 [Rex](https://www.superlogical.com/rex/) 的终端窗格：
画面实时显示，鼠标键盘直接操作；另外提供一组命令式子命令，让 agent 不必盯着画面
猜坐标，而是按**控件**驱动 UI。

- **画面** —— 模拟器的 `-streamOutput` 共享内存 → Kitty graphics protocol。
  窗格里是真像素而不是字符画，稳定 60fps。
- **操作** —— `hdc shell uinput` 注入触摸与按键，点击误差约 3 个设备像素。
- **给 agent** —— `ui` 产出控件树（带中心坐标），`click --text/--id` 按控件点，
  `wait` 等界面就绪，`shot` 出图，退出码即控制流。
- 零第三方依赖，单个二进制。

## 安装

需要 macOS，以及 Rex 与 DevEco Studio 提供的模拟器和 `hdc`。

```bash
git clone https://github.com/isfk/rex-ohos.git
cd rex-ohos && go build -o rex-ohos .
```

或者直接：

```bash
go install github.com/isfk/rex-ohos@latest
```

放到 PATH 里即可，例如 `~/Projects/bin`。

## 30 秒跑起来

```bash
rex-ohos doctor                     # 环境自检：hdc / 模拟器 / 共享内存 / 窗格
rex-ohos up "Pura 90 Pro"           # 无窗口启动模拟器并导出画面
rex run --split=below -- rex-ohos   # 在 Rex 窗格里显示它
```

窗格里：左键点按、拖动滑动、滚轮翻页、直接打字、`Ctrl-C` 退出。

## 为什么能行

两件事凑在一起：

1. **模拟器能把画面吐出来**。`Emulator -streamOutput` 会把每一帧写进 POSIX 共享内存
   `/emu-shm-frame-<hdcPort>`，格式是 44 字节头 + RGBA8888。
2. **Rex 的终端核心能画图**。Rex 基于 `libghostty-vt`，支持 **Kitty graphics protocol**，
   于是"图片"可以像文字一样被直接画进窗格——不是字符画，是真像素。

输入走另一条路：`hdc shell uinput -T ...` 把触摸事件注入模拟器。

## 给 agent 用：命令式子命令

镜像模式是给人看的。agent 更适合"一条命令进去、一条结果出来"——不用盯着画面猜坐标，而是按**控件**定位：

```bash
rex-ohos shot                      # 截一张图，打印绝对路径
rex-ohos ui                        # 打印控件树（含中心坐标）
rex-ohos ui -all                   # 连无 id 无文本的节点也列出来
rex-ohos ui -json                  # 原始 JSON，交给程序处理
rex-ohos click --id home.measure   # 按控件 id 点
rex-ohos click --text 测量          # 按文本点（包含匹配）
rex-ohos click 628 1500            # 按坐标点
rex-ohos click --text 开启 --long   # 长按
rex-ohos text "hello 你好"          # 输入文字
rex-ohos swipe up                  # 滑动：up/down/left/right（-d 距离）
rex-ohos key back                  # 按键：back/home/power/enter/up/down…
rex-ohos launch com.ktkt.hmos.jys  # 按包名拉起应用
rex-ohos wait --text 测量完成        # 等界面出现某控件（--gone 等它消失）
```

`ui` 的输出长这样，右边的 `@x,y` 就是可直接点的中心：

```
Tabs #main.tabs  @628,1448  [0,137][1256,2760]  [焦点]
    Button "开启"  @1038,929  [933,859][1144,999]  [可点]
  Text #home.measure.label "线格式 / 桥接 / SQLite"  @261,1849
      Button "测量"  @1038,2056  [933,1986][1144,2126]  [可点]
```

底层用的是设备自带的 `snapshot_display` 和 `uitest dumpLayout`，所以**控件坐标是系统给的，不是靠图像识别猜的**。

`wait` 是脚本能跑稳的关键——没有它，agent 只能 `sleep` 一个拍脑袋的秒数：

```
$ rex-ohos wait --text 水平仪 --timeout 8s
✅ 0.7s 达成：Text "水平仪"

$ rex-ohos wait --text 不存在的文字 --timeout 3s
❌ 超时 3s，仍未等到控件出现（text="不存在的文字"）   ← exit 1
```

连起来就是完整的 UI 验证闭环：

```bash
rex-ohos launch com.ktkt.hmos.jys
rex-ohos wait --text 水平仪
rex-ohos shot -o /tmp/before.jpeg
rex-ohos click --text 开启
rex-ohos wait --text 相机已开 --timeout 5s
rex-ohos shot -o /tmp/after.jpeg
```

## 用法

```bash
go build -o rex-ohos .

# 1. 看一眼环境（hdc / 模拟器 / 共享内存 / 窗格尺寸）
./rex-ohos doctor

# 2. 无窗口启动一个模拟器，并让它导出画面
./rex-ohos up "Pura 90 Pro"        # 默认 hdc 端口 12345
./rex-ohos up --window "Pura 90 Pro"   # 想同时看模拟器自己的窗口就加这个

# 3. 在 Rex 里开一个窗格跑起来
rex run --split=below --ratio 55 -- ./rex-ohos
```

| 参数 | 说明 |
|---|---|
| `-port N` | 指定 hdc 端口；不填则自动从 `hdc list targets` 里挑 `127.0.0.1:N` |
| `-fps N` | 最高帧率，默认 60（模拟器源码率就是 60）；想省 CPU 就调低 |
| `-no-input` | 只看画面，不注入输入 |
| `-dry-run` | 只打印要下发的命令，不真的执行 |
| `-debug` | 把事件、几何、hdc 往返写进日志文件（不写终端） |
| `-log FILE` | 指定 `-debug` 的日志路径，默认 `/tmp/rex-ohos.log` |
| `-stats` | 每 2 秒输出帧率与分段耗时 |
| `-drag-speed N` | 拖动时允许的最大手指速度（设备像素/秒），默认 250；高了会惯性滑过头，低了会滚不到位 |
| `-scroll-step N` | 滚轮每格滚动 = 屏高/N，默认 32；**值越大滚得越少** |

滚轮：一格 = 1/32 屏高（`-scroll-step` 可调），多做会合并成一次拖拽，多做会合并成一次拖拽，避免排队后"停不下来"。
| `-dump FILE` | 把第一帧缩放结果存成 PNG（排查颜色问题用） |

操作：

| 输入 | 效果 |
|---|---|
| 鼠标左键 | 点按 |
| 鼠标拖动 | 滑动（滚动列表、翻页） |
| 滚轮 | 一次滚 1/32 屏高，连转会合并成一次拖拽 |
| 键盘字符 | 输入到模拟器，ASCII 和中文都行 |
| Enter / Backspace / Tab / 方向键 | 对应手机按键 |
| Ctrl-C | 退出镜像 |

打字会攒 40ms 再发一次，避免每个字符都跑一次 hdc（单次要 80ms）。按键前
会先把待发的文字冲出去，保证顺序。

文字按字符类型走两条通道，顺序严格保持：

| 字符 | 通道 | 代价 |
|---|---|---|
| ASCII | `uinput -K -t` | 约 80ms |
| 中文 / 表情 | `uitest uiInput text` | 约 950ms，且只能打进**当前已聚焦**的输入框 |

## 坐标是怎么对齐的

点击偏移 / 画面拉伸是这类工具最容易翻车的两件事，这里的结论都是实测踩出来的：

1. **格子像素尺寸必须问 Rex**。`TIOCGWINSZ` 的 `xpixel/ypixel` 是 0；
   `CSI 16 t` 回的是「点」不是像素（实测 8×16，真实是 14×32，两者比例还
   不一致，不能乘个系数了事）。唯一靠谱的是
   `rex block call -b $REX_BLOCK size` 的 `cell_width_px` / `cell_height_px`。
   **拿错会同时踩两个坑**：图片被终端二次缩放变形；像素鼠标坐标全部越界被丢。
2. **这个值会变**。窗格没被客户端显示时，Rex 返回占位值 8×16；一旦真的出现在
   屏幕上才变成真实的 14×32。所以程序每 3 秒回问一次，变了就重新适配。
3. **像素级鼠标**。默认 SGR 鼠标只报"点到了第几个格子"，一格就是 14×32 像素，
   小按钮点不准。启动时额外开启 kitty 的 `?1016`（`mouse_format_sgr_pixels`），
   事件里带的就直接是设备像素。可用性通过 `rex block call modes` 确认。
4. **每帧把光标钉回锚点**。终端里任何一行文本输出都会推动光标，图像跟着往下跑，
   而命中测试还按原位算——于是"看起来对、点起来偏"。所以绘制前一律
   `CSI 行;列 H` 归位，且调试日志绝不写终端。

映射链（像素级，实测误差 ≈ 3 设备像素）：

```
鼠标像素 - 图像偏移 → / 图像像素尺寸 × 流分辨率 → × 真机/流 比例 → uinput
```

## 共享内存帧格式

实测反推出来的，模拟器 26.0.1.200：

| 偏移 | 类型 | 含义 |
|---|---|---|
| 0 | u32 | 魔数 `HMFR`（`0x52464D48`） |
| 4 | u32 | 就绪标记 |
| 8 | u32 | 帧序号（用来判断有没有新帧） |
| 12 | u32 | 填充 |
| 16 | u64 | 时间戳（纳秒） |
| 24 | u32 | 宽 |
| 28 | u32 | 高 |
| 32 | u32 | 保留 |
| 36 | u32 | 保留 |
| 40 | u32 | payload = 宽×高×4 |
| 44 | … | RGBA8888 像素，逐行 |

注意**流分辨率 ≠ 真机分辨率**。例如 Pura 90 Pro 真机是 1256×2760，流出来的是 900×1978
（等比缩小），所以输入坐标要按 `真机/流` 的比例换算一次。

## 踩过的坑

- **`hdc shell` 不能从 stdin 喂命令**。会打印 `Not support stdio TTY mode` 然后
  `Command aborted`，命令全被吞掉。所以每条命令单独 fork 一次 hdc。
- **`uinput -T -m x1 y1 x2 y2` 的第 5、6 个参数不是 keep time**。keep time 要用 `-k`，
  位置参数是另一根手指的坐标；写 `0 300` 会报 `invalid keep times`。
- **拖动会被系统"甩"出去，得按速度而不是时长来控制**。松手时系统根据手势
  速度决定是否加惯性，实测（连续 5 步、每步 40px、总拖 200px）：

  | 手指速度 | 实际滚动 | 倍数 |
  |---|---|---|
  | 500 px/s | 330px | 1.65x ❌ |
  | **250 px/s** | **200px** | **1.00x** ✅ |
  | 125 px/s | 90px | 0.45x（太慢滚不到位）|

  所以不是给固定平滑时长，而是按距离反推 `smooth = 距离×1000/速度`：
  小距离自动很短（跟手），大跳才拉长。`-drag-speed` 可调，默认 250。
  另外平滑时长**不能给 0**，设备端会完全不产生移动事件（表现为"按住拖不动"）。
- **滚轮不能用 `d/m/u` 拼，要用 `-g`**。用 d/m/u 松手时手势速度很高，
  系统当成"甩"，加上惯性后实际滚动量是拖拽距离的 **2.4 倍**（拖 172px 滚了
  410px），完全不可控。试过末尾停顿（无效，还是 410px）、加长平滑时间
  （172px/300ms → 210px）、拆成 4 段小移动（280px），都压不住。
  换成 `uinput -T -g`（pressTime 500ms + totalTime 1000ms）后实测
  **172px 拖 → 160px 滚（0.93 倍）**，两格合并 344px → 360px（1.05 倍），
  可以按格精确控制。代价是一次至少 1 秒，但滚轮是离散事件、配合合并逻辑
  连转多格只会执行一次拖拽。
- **`uinput -M -s`（滚轮事件）在设备上不生效**。它只打印 `scroll wheel N`，
  画面纹丝不动——模拟器没把鼠标滚轮映射成列表滚动。
- **中文要走 `uitest`，`uinput` 吃不下**。`uinput -K -t '你好'` 直接报
  `The character of index 0 is invalid`（`café` 在第 3 个字节就失败），模拟器自带的
  `Emulator -fill "<id> <text>"` 也一样只支持 ASCII。中文只能走
  `uitest uiInput text`——它走的是无障碍/剪贴板通道，支持 Unicode，也是这套工具里
  唯一能吃中文的路径。设备上的 `paste` 是 Unix 的文本合并、`ime` 是输入法管理，
  都不是剪贴板通道，别走错。
- **鼠标模式 `-M` 在设备上拖拽无效**（实测页面不响应），只能用触摸模式 `-T`，
  而且两者速度一样（约 13 次/秒）。
- **共享内存要拷贝再缩放**。那块缓冲区模拟器正在写，直接读会拿到"半新半旧"
  的帧，拖动画面时表现为抖动/横条。`Snapshot` 用「读序号 → memcpy → 再读序号」
  校验：900×1978 是约 178 万**像素**，RGBA8888 实际要拷 **7,120,800 字节
  （约 6.8 MiB）**。这是**尽力检测**——两次序号相同只能说明拷贝期间没观察到
  新帧发布，共享内存本身没有锁也没有双缓冲，不能保证绝对不撕裂。
- **手势必须严格配对 `down -> move* -> up`**。早先在抬手时又补发了一次
  `uinput -T -c`（点击），等于"一个没松手的手势 + 一次额外点击"：底部上滑的
  浏览器动画会播两遍，那根手指也永远不抬起。`gesture_test.go` 锁死了这条。
- **`-t`（文字）不能和其他动作混用**，会报 `The text command cannot be used with
  other commands`。但 `-d`/`-u`/`-i` 可以组合成一条：按键、长按、双击就是这么
  发的。需要"按下→移动→抬起"时仍然分三条，靠 shell 串行保证顺序（`-m` 会在
  设备上阻塞到动画结束，正好当天然的等待）。
- **`CSI 16 t` 回的不一定是像素**。在 Rex 这里它是「点」：格子 8×16，
  真实设备像素是 14×32，比例还不一致，乘系数救不回来。
- **窗格没显示时 Rex 报的是占位值**。`size` 会回 8×16 + `owner: null`，
  等它真的被画到屏幕上才给出真实值，所以不能只在启动时问一次。
- **盒式缩放的除数必须用真实采样数**。用比例取整会让均值超过 255，`byte()` 一回绕，
  画面就变成彩虹斜纹。`scale_test.go` 里留了回归测试。
- **Kitty 用 `f=32`（RGBA）**。`f=24`（RGB）还留着开关，但在 Rex 上没有验证过。
- **调试日志绝对不能写终端**。写一行 stderr 就把光标推一行，图像跟着下移，
  点击立刻开始偏移。所以 `-debug` 一律写文件（默认 `/tmp/rex-ohos.log`）。

## 性能

实测（Pura 90 Pro，源 900×1978，窗格 80×24）：

```
[stat] 渲染 59.7 fps（上限 60），scale 1.9ms，编码 2.0ms，写 0.6ms，单帧 110 KB
```

模拟器本身能稳定出 **60fps**，所以整条链路的目标就是别掉队。踩过的三个瓶颈：

1. **缩放 6.4ms** → 按行切给多核并行，降到 **1.9ms**。
2. **每帧 37 次小 write** → 攒进一个缓冲、**一次写出**。写入只花 0.6ms，
   真正贵的是系统调用次数，不是带宽（单帧才 110KB，zlib 压得很狠）。
3. **节拍照"渲染结束"推进**（最隐蔽）。处理耗时被叠加进帧间隔，
   60fps 的源硬生生掉到 47fps。改成按"帧开始处理的时刻"推进后立刻跑满。
   另外等待必须一次睡到位，靠 1ms 轮询的话光睡眠粒度误差就要吃掉十几帧。

## 已知限制

- 只在 **macOS** 验证过。模拟器的 `-streamOutput` 本身就只支持 Linux/macOS。
- 画面是**整帧重传**（zlib 压缩 + base64 + 分块 APC），没有做脏矩形或视频编码。
  大窗格 + 高帧率会吃 CPU，`-fps` 调低一点更舒服。
- 中文输入依赖 `uitest`，需要目标输入框**已聚焦**；在真机上可能要先打开
  UxTestService（模拟器上开箱可用）。
- 滚动是模拟滑动手势（一格 = 1/32 屏高，`-scroll-step` 可调），不是真滚轮事件。

## 文件结构

| 文件 | 职责 |
|---|---|
| `main.go` | 主循环、几何计算、子命令分发 |
| `shm.go` | 共享内存打开与帧头解析 |
| `scale.go` | 盒式缩小 / 双线性放大 |
| `kitty.go` | Kitty graphics protocol 编码与分块 |
| `tty.go` | raw 模式、窗格像素尺寸 |
| `cellsize.go` | 问 Rex 要真实格子像素与鼠标模式（含 CSI 16t 回退） |
| `input.go` | SGR 鼠标 / 按键 / 文字序列解析 |
| `device.go` | hdc + uinput 输入注入（含拖动合并） |
| `selftest.go` | `testkitty` 自检与 PNG 落盘 |
| `ui.go` | 命令式子命令：截图 / 控件树 / 按控件点击 / 输入文字 |
| `action.go` | 脚本化动作：滑动 / 按键 / 拉起应用 / 等待界面 |
| `LICENSE` | MIT |
