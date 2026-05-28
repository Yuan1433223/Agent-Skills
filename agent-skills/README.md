# Agent 架构工程设计蓝图

从Claude Code CLI提炼的可复用Agent架构设计精华。

## 架构全景

```
核心循环（自主推理）
    ├─ 扩展系统（依赖倒置）
    │   ├─ Commands（用户交互扩展）
    │   ├─ Tools（能力单元标准化）
    │   ├─ Skills（可复用工作流）
    │   └─ Hooks（生命周期扩展）
    │
    ├─ 上下文管理（Token预算）
    │   ├─ 自动压缩（主动管理）
    │   └─ 自愈机制（优雅降级）
    │
    ├─ 记忆系统（长期知识）
    │   ├─ 三层记忆（Working/Episodic/Semantic）
    │   └─ 预取优化（隐藏IO延迟）
    │
    └─ 多Agent协调（并行编排）
        ├─ 三级隔离（Sync/Async/Fork）
        └─ Cache共享（降低成本）
```

## 快速导航

### [01 核心推理循环](./01-core-loop/)
**为何设计**：while(true)让模型自主决定何时停止。
**核心价值**：流式并行执行 + 自愈机制 = 真正的自主Agent。

### [02 扩展系统](./02-extension-system/)
**为何设计**：依赖倒置，让核心不依赖具体实现。
**核心价值**：Command + Tool + Skill + Hook = 四层扩展能力。

### [03 上下文管理](./03-context-management/)
**为何设计**：Token溢出是硬约束，必须有预算感知和降级策略。
**核心价值**：自愈机制让90%错误场景自动恢复。

### [04 多Agent协调](./04-multi-agent/)
**为何设计**：复杂任务需要分解和并行，单Agent无法应对。
**核心价值**：三级隔离 + Fork Cache共享 = 高效并行。

### [05 记忆系统](./05-memory-system/)
**为何设计**：Agent需要跨会话的知识积累。
**核心价值**：三层记忆 + 预取优化 = 长期记忆 + 实时响应。

## 核心设计精华

### 1. while(true) + 流式并行 + 自愈
**可复用点**：状态机模式、流式执行、自愈优先于报错。

### 2. Tool抽象 + Hooks生命周期
**可复用点**：依赖倒置、Zod schema、函数式配置。

### 3. 引导消息 + 三级降级
**可复用点**：引导而非截断、Prompt Too Long三级降级、isMeta标记。

### 4. 三级隔离 + Fork Cache共享
**可复用点**：Sync/Async/Fork、权限不继承、统一占位符共享Cache。

### 5. 三层记忆 + 预取 + Token预算
**可复用点**：Working/Episodic/Semantic、预取隐藏延迟、Token硬约束。

## 设计模式应用

| 模式 | 应用 | 价值 |
|---|---|---|
| 状态机 | 核心循环 | 避免栈溢出，状态迁移清晰 |
| 依赖倒置 | Tool抽象 | 核心不依赖具体工具 |
| 策略模式 | 压缩降级 | 多级降级策略灵活切换 |
| 责任链 | Hooks | 多个hook顺序执行 |
| 观察者 | 记忆更新 | 文件变更实时通知 |
| 代理模式 | Fork Cache | 降低并行成本 |

## 学习路径

### 架构师：理解设计决策
1. 阅读每个模块README的"为何设计"
2. 理解"为何选A不选B"的权衡取舍
3. 对照"设计模式应用"理解抽象层次

### 工程师：理解核心实现
1. 阅读README理解意图
2. 阅读src/理解核心逻辑（已精简）
3. 用@链接跳转原源码理解完整实现

### AI助手：理解可复用模式
1. 每个README极简凝练，易于解析
2. @链接精准跳转源码片段
3. "可复用经验"章节提供抽象总结

## 架构演进

```
v1: 一问一答 → while(true)循环
v2: 串行执行 → 流式并行
v3: 错误终止 → 自愈机制
v4: 单Agent → 多Agent协调
v5: 无记忆 → 三层记忆系统
```

每一步演进都解决了特定工程问题。

## 直接复用

每个模块的`src/`目录都包含精简可运行的代码：

- `01-core-loop/src/query-loop-core.ts` → 任何Agent系统
- `02-extension-system/src/extension-core.ts` → 工具扩展框架
- `03-context-management/src/context-manager.ts` → Token预算管理
- `04-multi-agent/src/multi-agent-core.ts` → 并行任务编排
- `05-memory-system/src/memory-system-core.ts` → 长期记忆

可直接集成到其他项目，无依赖耦合。

---

**详细设计总结**：[DESIGN_SUMMARY.md](./DESIGN_SUMMARY.md)