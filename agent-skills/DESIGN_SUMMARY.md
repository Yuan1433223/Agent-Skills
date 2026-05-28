# Agent架构工程设计精华

## 工程设计闭环

```
用户意图
    ↓
[核心循环] while(true) 自主推理
    │
    ├─→ [扩展系统] Commands → Tools → Skills → Hooks
    │   └─ 依赖倒置：核心定义接口，扩展实现接口
    │
    ├─→ [上下文管理] Token预算 → 自动压缩 → 自愈
    │   └─ 策略模式：三级降级，优雅降级
    │
    ├─→ [记忆系统] 预取 → 相关性计算 → 注入 → 淘汰
    │   └─ 观察者模式：文件变更通知
    │
    └─→ [多Agent] 同步/异步/Fork → 权限隔离 → Prompt Cache共享
        └─ 代理模式：Fork共享Cache降低成本
```

## 核心可复用设计

### 1. while(true) + 流式并行 + 自愈

**可复用点**：
- 状态机替代递归（避免栈溢出）
- 流式输出 + 流式执行（降低感知延迟30%+）
- 自愈优先于报错（90%错误场景自动恢复）

**源码**：`01-core-loop/src/query-loop-core.ts`

### 2. Tool抽象 + Hooks生命周期

**可复用点**：
- 依赖倒置：核心不依赖具体工具
- Zod schema：运行时验证 + 编译时类型
- 函数式配置：`isConcurrencySafe(input)` 动态决策
- Hook三层抽象：command/prompt/callback

**源码**：`02-extension-system/src/extension-core.ts`

### 3. 引导消息 + 三级降级

**可复用点**：
- 引导而非截断：让模型自主决定优先级
- Prompt Too Long：collapse → compact → error
- Max Output Tokens：注入恢复消息让模型续写
- isMeta标记：区分系统注入和用户输入

**源码**：`03-context-management/src/context-manager.ts`

### 4. 三级隔离 + Fork Cache共享

**可复用点**：
- Sync/Async/Fork：按需选择隔离级别
- 权限不继承：显式传递，防止权限提升
- Fork Cache：统一占位符让N个子任务共享prefix
- 子Agent复用主循环：架构统一

**源码**：`04-multi-agent/src/multi-agent-core.ts`

### 5. 三层记忆 + 预取 + Token预算

**可复用点**：
- Working/Episodic/Semantic：不同生命周期和淘汰策略
- 预取隐藏延迟：CPU时间隐藏IO延迟
- Token硬约束：15%预算，相关性排序注入
- 多因子相关性：关键词+语义+时间+频率
- 混合淘汰：相关性为主，LRU为辅

**源码**：`05-memory-system/src/memory-system-core.ts`

## 设计模式总览

| 模式 | 应用模块 | 解决的问题 |
|---|---|---|
| 状态机 | 核心循环 | 多轮交互避免栈溢出 |
| 依赖倒置 | 扩展系统 | 核心不依赖具体实现 |
| 策略模式 | 上下文管理 | 多级降级策略灵活切换 |
| 责任链 | Hooks系统 | 多个hook顺序执行 |
| 观察者 | 记忆系统 | 文件变更实时通知 |
| 工厂方法 | Agent创建 | 统一创建逻辑 |
| 代理模式 | Fork Cache | 降低并行成本 |
| 模板方法 | Skill | 定义工作流骨架 |

## 架构演进历史

```
v1: 一问一答 + 工具调用
    问题：无法处理多轮自主决策
    解决：while(true)循环

v2: 串行工具执行
    问题：并发工具等待，延迟高
    解决：流式并行执行

v3: 错误即终止
    问题：Token溢出直接报错
    解决：自愈机制 + 三级降级

v4: 单Agent串行
    问题：复杂任务无法并行
    解决：多Agent + Fork共享Cache

v5: 无记忆
    问题：每次从零开始
    解决：三层记忆 + 预取优化
```

## 学习路径

### 对于架构师

1. **理解设计动因**：每个模块的README都回答"为何这样设计"
2. **理解权衡取舍**：每个设计决策都有"为何选A不选B"
3. **理解可复用点**：标注"可复用经验"的章节

### 对于工程师

1. **读README**：理解架构意图
2. **读src/**：理解核心实现（已精简）
3. **跳转原源码**：理解完整实现（用@链接）

### 对于AI助手

1. **Readme是入口**：每个模块README极简
2. **@链接跳转**：精准定位源码片段
3. **设计模式总结**：提供可复用抽象

## 质量保证

- **源码精简**：只保留核心逻辑，删除注释和次要代码
- **代码灵活**：轻量化调整，不篡改原逻辑
- **文档凝练**：一句话说清设计动因，无废话
- **跳转精准**：@文件:行号，直接定位

## 可直接复用的模块

| 模块 | 复用场景 | 核心文件 |
|---|---|---|
| 核心循环 | 任何Agent系统 | `01-core-loop/src/query-loop-core.ts` |
| Tool抽象 | 工具扩展系统 | `02-extension-system/src/extension-core.ts` |
| 上下文管理 | Token预算管理 | `03-context-management/src/context-manager.ts` |
| 多Agent | 并行任务编排 | `04-multi-agent/src/multi-agent-core.ts` |
| 记忆系统 | 长期记忆 | `05-memory-system/src/memory-system-core.ts` |

每个模块都是独立可运行的，可直接集成到其他项目。