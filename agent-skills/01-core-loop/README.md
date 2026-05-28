# 核心推理循环

## 设计动因

**问题**：传统LLM应用一问一答，外部流程控制，无法处理多轮工具调用和自主决策。

**解决**：while(true)让模型自主决定何时停止，流式并行执行工具，自愈机制从错误中恢复。

**价值**：真正的自主Agent，无需人工干预即可完成复杂多步骤任务。

## 核心实现

```typescript
async function* queryLoop() {
  let state = { messages, tools, turnCount: 1 }

  while (true) {
    // 1. 上下文预处理（并发IO隐藏延迟）
    using prefetch = startMemoryPrefetch(state.messages)

    // 2. 流式调用模型
    for await (const msg of callModel(state)) {
      yield msg  // 实时输出

      // 3. 流式并行执行工具（不等模型输出完毕）
      if (msg.toolUse) executor.addTool(msg.toolUse)
      yield executor.getCompletedResults()
    }

    // 4. 自愈机制
    if (isPromptTooLong) { compact(); continue }
    if (isMaxOutputTokens) { injectRecovery(); continue }

    // 5. 决定是否继续
    if (needsFollowUp) { state = nextState; continue }
    return
  }
}
```

## 关键设计决策

### 1. 为什么用while(true)而非递归？
**状态机优势**：
- 避免栈溢出（复杂任务可达100+轮）
- 状态迁移清晰可测
- `continue`统一跳转，不散落各处

### 2. 为什么流式并行？
**延迟优化**：
```
传统：模型输出(30s) → 执行工具(5s) = 35s总延迟
优化：模型输出中即开始执行 → 25s总延迟
```
用户感知延迟降低30%+。

### 3. 为什么需要自愈？
**用户体验**：错误率5-10%（prompt过长、输出截断），自愈让90%错误场景自动恢复，无需人工介入。

## 源码跳转

- @src/query-loop-core.ts 核心骨架（已精简）
- @query.ts:241-1729 完整实现
- @query.ts:652-863 流式并行执行
- @query.ts:1062-1356 自愈机制

## 设计模式

**状态机模式**：用`state`变量承载跨迭代状态，`continue`触发状态迁移。

**生成器模式**：`yield`实时输出，让上层看到进度，不阻塞执行。

## 可复用经验

1. **并发IO隐藏延迟**：`using prefetch = startIO()` 在CPU密集任务期间并发IO
2. **自愈优先于报错**：所有错误场景都有恢复路径，分优先级尝试
3. **状态机替代递归**：复杂多轮交互用while+state，不用递归调用