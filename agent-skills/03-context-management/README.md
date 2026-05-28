# 上下文管理

## 设计动因

**问题**：LLM的context window是硬约束，传统应用在token溢出时直接报错终止。

**解决**：Token预算感知 + 自动压缩 + 自愈机制 = 优雅降级而非崩溃。

**价值**：让Agent从错误中自动恢复，用户体验从"报错终止"变成"继续运行"。

## 核心设计

### 1. Token预算管理：引导而非截断

**为何设计**：硬截断会丢失重要上下文，引导消息让模型自主决定优先级。

```typescript
// 错误做法：硬截断
if (tokens > budget) {
  truncate(messages)  // 丢失信息
}

// 正确做法：注入引导消息
if (outputTokens / budget >= 0.75) {
  messages.push({
    content: `Token budget at 75%. Wrap up or continue if critical work remains.`,
    isMeta: true  // 系统注入，非用户输入
  })
  // 让模型自主决定是否继续
}
```

**价值**：
- 模型保留决策权，可能选择"只做最重要的事"
- 用户体验：看到Agent自我约束，而非突然终止

### 2. 自愈机制：三级降级

**为何设计**：错误发生时，优先尝试恢复，而非直接返回错误。

```
错误检测
    ↓
第一层：保留粒度的collapse drain（快速，损失小）
    ↓ 失败
第二层：全量摘要的compact（完整，损失大）
    ↓ 失败
第三层：返回错误（放弃，用户感知）
```

**Prompt Too Long自愈**：
```typescript
if (isPromptTooLong(lastMessage)) {
  // 第一层：context-collapse drain
  const drained = collapseDrain(messages)
  if (drained.committed > 0) {
    messages = drained.messages
    continue  // 重试
  }

  // 第二层：reactive compact
  const compacted = await compact(messages)
  if (compacted) {
    messages = compacted
    continue  // 重试
  }

  // 第三层：返回错误
  return { reason: 'prompt_too_long' }
}
```

**Max Output Tokens自愈**：
```typescript
if (isMaxOutputTokens(lastMessage) && retryCount < 3) {
  // 注入恢复消息，让模型"续写"
  messages.push({
    content: `Output token limit hit. Resume directly — no apology.
              Pick up mid-thought if that is where the cut happened.`,
    isMeta: true
  })
  continue  // 模型会接着刚才的内容继续
}
```

**价值**：
- 90%的溢出场景自动恢复，用户无感知
- 失败时才返回错误，用户知道尝试过恢复

### 3. 自动压缩：主动管理上下文

**为何设计**：等到token溢出再压缩已经晚了，主动监控并提前压缩。

```typescript
// 每轮循环检查token数
const tokenCount = estimateTokens(messages)

if (tokenCount > threshold * 0.8) {  // 80%水位线
  // 启动独立的compact agent
  const compacted = await runCompactAgent(messages)

  // 告知用户发生了压缩
  yield {
    type: 'system',
    subtype: 'compact_boundary',
    summary: compacted.summary,
    tokensBefore: tokenCount,
    tokensAfter: compacted.tokens
  }

  messages = compacted.messages
}
```

**Compact Agent原理**：
```
原始对话（200k tokens）
    ↓ 独立的compact agent
[摘要：用户想要X，做了Y，结果是Z]
[保留尾部10条原始消息]
    ↓
压缩后对话（20k tokens）
```

**价值**：
- 用户看到"压缩发生"，而非突然"上下文丢失"
- 保留尾部消息，最近的工作不丢失

### 4. Token追踪：实时感知

**为何设计**：模型输出的token数是运行时才知道的，必须实时追踪。

```typescript
// 流式累积token
let totalTokens = 0

for await (const msg of callModel()) {
  if (msg.type === 'stream_event' && msg.event.type === 'message_delta') {
    totalTokens += msg.event.usage.output_tokens
  }
}

// 跨压缩边界追踪
if (compactionResult) {
  taskBudgetRemaining -= preCompactTokens
}
```

**价值**：
- 准确知道剩余预算
- 支持跨压缩边界的task_budget特性

## 设计模式

| 模式 | 应用 | 价值 |
|---|---|---|
| 策略模式 | 三级降级 | 灵活选择恢复策略 |
| 模板方法 | 自愈流程 | 统一的自愈骨架 |
| 观察者 | Token追踪 | 实时感知状态 |

## 源码跳转

- @src/context-manager.ts 核心逻辑
- @query.ts:1062-1183 Prompt Too Long自愈
- @query.ts:1188-1256 Max Output Tokens自愈
- @query.ts:453-543 自动Compact

## 可复用经验

1. **引导优于截断**：让模型自主决定优先级，而非硬丢信息
2. **多级降级**：从低损失到高损失，尽最大努力恢复
3. **透明降级**：告知用户发生了什么，而非悄悄修改
4. **主动管理**：在溢出前就行动，而非等到崩溃
5. **isMeta标记**：区分系统注入消息和用户输入，让模型知道来源