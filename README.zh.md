<div align="center">
  <p>
    <picture>
      <source media="(prefers-color-scheme: dark)" srcset="assets/logo-lockup-dark.svg">
      <img src="assets/logo-lockup-light.svg" alt="San" width="192">
    </picture>
  </p>
  <p><strong>开销最小，Agent 最强。</strong></p>
  <p>上下文精简，原生性能，从里到外都开放。</p>
  <p>
    <a href="https://github.com/genai-io/san/releases"><img src="https://img.shields.io/github/v/release/genai-io/san?style=flat-square" alt="Release"></a>
    <a href="https://genai-io.github.io/san/index.zh.html"><img src="https://img.shields.io/badge/%E5%AE%98%E7%BD%91-305C9F?style=flat-square" alt="官网"></a>
    <a href="https://genai-io.github.io/san/getting-started.zh.html"><img src="https://img.shields.io/badge/%E5%BF%AB%E9%80%9F%E5%BC%80%E5%A7%8B-305C9F?style=flat-square" alt="快速开始"></a>
    <a href="docs/index.md"><img src="https://img.shields.io/badge/%E6%96%87%E6%A1%A3-305C9F?style=flat-square" alt="文档"></a>
    <a href="https://www.producthunt.com/products/san?launch=san"><img src="https://img.shields.io/badge/Product%20Hunt-da552f?style=flat-square&logo=producthunt&logoColor=white" alt="Product Hunt"></a>
    <a href="LICENSE"><img src="https://img.shields.io/badge/license-Apache%202.0-blue?style=flat-square" alt="License"></a>
  </p>
  <p>
    <a href="README.md">English</a> · <strong>简体中文</strong>
  </p>
  <p>
    <a href="https://genai-io.github.io/san/intro.html?variant=readme"><picture>
      <source media="(prefers-color-scheme: dark)" srcset="assets/san-intro-dark.gif">
      <img src="assets/san-intro.gif" alt="San 动态简介" width="720">
    </picture></a>
  </p>
  <sub><a href="https://genai-io.github.io/san/intro.html?variant=readme">打开高清完整版 ↗</a></sub>
</div>

## 为什么选 San

- **小而快** —— 单个原生 Go 二进制，保持精简的上下文开销，无需 Node.js 或 Python。
- **更少预设的 Agent 框架** —— 不绑定模型厂商，通过统一接口，使用 system prompt、persona、skills 和工具塑造 Agent 行为。
- **多 Agent 协作** —— 子 Agent 协作、跨会话 `/group` 通信，以及用 `san desk` 让 AI 辅助管理多个会话，介入深度由你掌控。
- **控制与可观测性** —— 配置执行权限，检查模型上下文与工具调用。

[功能](docs/features.zh.md) · [架构](docs/concepts/architecture.md)

<sub>*关于名字 —— **San**，即 **三**，符号取自 **☰**。语出《道德经》「三生万物」—— 一个运行时即可化身为任意 Agent，并以三步循环运转（推理 → 行动 → 观察）。命令仍是 `san`。*</sub>

## 安装

**macOS / Linux** — 任选一种：

```bash
# Homebrew
brew install genai-io/san/san

# 或使用安装脚本
curl -fsSL https://raw.githubusercontent.com/genai-io/san/main/install.sh | bash
```

**Windows (PowerShell)**

```powershell
irm https://raw.githubusercontent.com/genai-io/san/main/install.ps1 | iex
```

<details>
<summary><b>其他安装方式、更新与卸载</b></summary>

**卸载**

```bash
# macOS / Linux
curl -fsSL https://raw.githubusercontent.com/genai-io/san/main/install.sh | bash -s uninstall
```

```powershell
# Windows (PowerShell)
& ([scriptblock]::Create((irm https://raw.githubusercontent.com/genai-io/san/main/install.ps1))) uninstall
```

**通过 Go Install（需要 Go 1.26.9+）**

```bash
go install github.com/genai-io/san/cmd/san@latest
```

**从源码构建**

```bash
git clone https://github.com/genai-io/san.git
cd san
go build -o san ./cmd/san
mkdir -p ~/.local/bin && mv san ~/.local/bin/
```

**更新**

- **自动更新：** 后台安装新版本，状态栏提示重启。
- **手动更新：** 运行 `san update`；Homebrew 安装使用 `brew update && brew upgrade genai-io/san/san`。Homebrew 配方每天同步，新版本发布后可能稍有延迟。
- **关闭自动更新：** 在 `/settings` › General 中设置，或设置 `SAN_DISABLE_AUTOUPDATE=1`。

</details>

## 使用

运行 `san`，按提示选择模型并添加 API key。

```bash
san                          # 交互模式
san desk                     # 打开多会话中控台
san "解释这个函数"            # 一次性运行
san -p "做某件事"             # print 模式（无 TUI），可管道
san --continue               # 恢复最近的会话
san --resume                 # 选择历史会话恢复
```

使用 `san --help` 查看命令行选项，使用 `/help` 查看交互命令。

## 基准测试：San vs Claude Code

在 Apple Silicon 上对比 [Claude Code](https://claude.ai/code) v2.1.112，使用相同模型（`claude-sonnet-4-6`）：

| 指标 | San | Claude Code | 优势 |
|--------|---------|-------------|-----------|
| 下载大小* | 8.5 MB | 63 MB（+ Node.js 112 MB） | **小 7.4 倍** |
| 磁盘占用* | 23 MB | 175 MB | **小 7.6 倍** |
| 启动耗时 | ~0.01s | ~0.20s | **快 20 倍** |
| 启动内存 | ~32 MB | ~189 MB | **省 5.8 倍** |
| 简单任务 | ~2.4s / 39 MB | ~10.4s / 286 MB | **快 4.3 倍、省内存 7.3 倍** |
| 工具调用任务 | ~3.3s / 39 MB | ~26.0s / 285 MB | **快 7.9 倍、省内存 7.2 倍** |
| 框架上下文开销† | ~2.3k token | ~20.9k token | **省约 9 倍** |

<sub>*发行体积（`darwin/arm64` `.tar.gz` / 二进制）于 `#954`（原生 HTTP driver + `-trimpath`）后实测；下载对比不含 Node.js。†上下文开销 = 空回合下的 system prompt + 工具 schema，单独在 San v1.22.0 与 Claude Code v2.1.220 上测量，[方法见此](docs/operations/benchmark.md#7-context-overhead-first-turn)；其余各行来自 v1.13.2 / v2.1.112 那次测试。</sub>

特性大体可比 —— 差距来自客户端开销，不是能力缺斤少两。详见 [San 对比 Claude Code](https://genai-io.github.io/san/vs-claude-code.zh.html) 与 [`docs/operations/benchmark.md`](docs/operations/benchmark.md)。

## 文档

- [在线文档](https://genai-io.github.io/san/docs.zh.html) · [支持模型](https://genai-io.github.io/san/models.zh.html) · [San 对比 Claude Code](https://genai-io.github.io/san/vs-claude-code.zh.html) · [博客](https://genai-io.github.io/san/blog.zh.html) —— 在官网直接阅读指南、模型接入说明、博客与详细对比。
- [开始使用](docs/guides/getting-started.md) —— 安装 San，运行第一个会话。
- [功能清单](docs/features.zh.md) · [功能博客](docs/blogs/index.md) —— 按功能浏览，或从实际场景入手。
- [操作指南](docs/guides/index.md) —— 配置和扩展 San。
- [文档总览](docs/index.md) —— 查找概念说明、包实现和贡献者资料。

## 相关项目

- [Claude Code](https://claude.ai/code) —— Anthropic 的 AI 编程助手
- [Aider](https://github.com/Aider-AI/aider) —— 终端中的 AI 结对编程
- [Continue](https://github.com/continuedev/continue) —— 开源 AI 编程助手

## 社区

两个入口 —— 国内用微信，海外用 Slack，欢迎入群一起讨论：

- **微信** — 关注公众号「极客外传」· 回复 `san` 或 `三` 入群
- **Slack** — [点击加入 Slack](https://join.slack.com/t/sanaico/shared_invite/zt-3zvfr8v6f-dchFpvpufY7fKA7tG7lhIg)

## 贡献

欢迎贡献！请阅读 [CONTRIBUTING.md](CONTRIBUTING.md) 中的指南。

## 许可证

Apache License 2.0 —— 详见 [LICENSE](LICENSE)。
