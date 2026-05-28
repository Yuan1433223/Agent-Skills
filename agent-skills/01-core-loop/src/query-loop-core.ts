/**
 * 核心推理循环 - 精简实现
 *
 * 设计意图：让模型自主决定何时停止，流式并行执行，自愈优先于报错
 */

type State = {
  messages: Message[]
  tools: Tool[]
  turnCount: number
  abortController: AbortController
}

async function* queryLoop(initialState: State): AsyncGenerator<Message> {
  let state = initialState

  // 主循环：状态机模式，用continue而非递归
  while (true) {
    // === 1. 上下文预处理（并发IO） ===
    // 设计意图：用CPU时间隐藏IO延迟，模型推理期间预取记忆
    const prefetch = startMemoryPrefetch(state.messages)

    // === 2. 流式调用模型 ===
    const executor = new StreamingToolExecutor(state.tools)
    const assistantMessages: Message[] = []
    const toolResults: Message[] = []
    let hasToolUse = false

    // 关键：流式输出，不等模型完成
    for await (const msg of callModel(state)) {
      yield msg  // 实时输出给用户

      if (msg.type === 'assistant') {
        assistantMessages.push(msg)

        // 核心洞察：模型还在输出时，已出现的工具调用就开始执行
        const toolCalls = extractToolCalls(msg)
        if (toolCalls.length > 0) {
          hasToolUse = true
          for (const call of toolCalls) {
            executor.addTool(call, msg)
          }
        }
      }

      // 并发执行：立即返回已完成的工具结果
      for (const result of executor.getCompletedResults()) {
        yield result
        toolResults.push(result)
      }
    }

    // === 3. 等待所有工具完成 ===
    if (hasToolUse) {
      for await (const result of executor.getRemainingResults()) {
        yield result
        toolResults.push(result)
      }
    }

    // === 4. 自愈机制 ===
    // 设计意图：所有错误场景都有恢复路径，而非直接报错

    const lastMsg = assistantMessages.at(-1)

    // 4.1 Prompt Too Long → 自动压缩
    if (isPromptTooLong(lastMsg)) {
      const compacted = await tryAutoCompact(state.messages)
      if (compacted) {
        state = { ...state, messages: compacted }
        continue  // 重试
      }
      // 压缩失败才报错
      yield createError('prompt_too_long')
      return
    }

    // 4.2 Max Output Tokens → 注入恢复消息
    if (isMaxOutputTokens(lastMsg)) {
      const recovery = createRecoveryMessage()
      state = {
        ...state,
        messages: [...state.messages, ...assistantMessages, recovery]
      }
      continue  // 让模型续写
    }

    // 4.3 Token Budget → 引导消息
    if (exceedsBudget(state.turnCount)) {
      const nudge = createBudgetNudge()
      state = {
        ...state,
        messages: [...state.messages, ...assistantMessages, nudge]
      }
      // 不自动continue，让模型决定
    }

    // === 5. 决定是否继续 ===
    if (!hasToolUse) {
      // 无工具调用 → Agent认为任务完成
      return
    }

    // 有工具调用 → 继续下一轮
    state = {
      ...state,
      messages: [...state.messages, ...assistantMessages, ...toolResults],
      turnCount: state.turnCount + 1,
    }

    // 消费预取的记忆（几乎肯定已settled）
    const memories = await prefetch.promise
    if (memories.length > 0) {
      state.messages.push(...formatMemories(memories))
    }

    continue  // 继续循环
  }
}

/**
 * 流式工具执行器 - 并发控制核心
 *
 * 设计意图：只读工具并发，写操作串行，Bash错误级联终止
 */
class StreamingToolExecutor {
  private queue: ToolExecution[] = []

  addTool(call: ToolCall, msg: Message) {
    const isSafe = this.isConcurrencySafe(call)
    this.queue.push({ call, msg, status: 'queued', isSafe })
    // 立即尝试执行
    this.processQueue()
  }

  private canExecute(isSafe: boolean): boolean {
    const running = this.queue.filter(t => t.status === 'running')
    return (
      running.length === 0 ||
      (isSafe && running.every(t => t.isSafe))
    )
  }

  private async processQueue() {
    for (const tool of this.queue) {
      if (tool.status !== 'queued') continue

      if (this.canExecute(tool.isSafe)) {
        tool.status = 'running'
        this.executeTool(tool).then(() => {
          tool.status = 'completed'
          this.processQueue()  // 完成一个，继续调度
        })
      } else if (!tool.isSafe) {
        break  // 写操作阻塞，后续也等待
      }
    }
  }

  *getCompletedResults(): Generator<Message> {
    for (const tool of this.queue) {
      if (tool.status === 'completed' && !tool.yielded) {
        tool.yielded = true
        yield tool.result
      }
    }
  }
}

/**
 * 自动压缩 - 三级降级策略
 *
 * 设计意图：尽可能保留上下文，从粒度到全量
 */
async function tryAutoCompact(messages: Message[]): Promise<Message[] | null> {
  // 第一层：context-collapse drain（保留粒度）
  const drained = collapseDrain(messages)
  if (drained) return drained

  // 第二层：reactive compact（全量摘要）
  const compacted = await compact(messages)
  return compacted

  // 第三层：失败，返回null让调用者处理
}

// === 工具函数 ===

function extractToolCalls(msg: Message): ToolCall[] {
  return msg.content.filter(c => c.type === 'tool_use')
}

function isPromptTooLong(msg: Message): boolean {
  return msg?.apiError === 'prompt_too_long'
}

function isMaxOutputTokens(msg: Message): boolean {
  return msg?.apiError === 'max_output_tokens'
}

function createRecoveryMessage(): Message {
  return {
    type: 'user',
    content: 'Output token limit hit. Resume directly. Pick up mid-thought.',
    isMeta: true,  // 告诉模型这是系统注入，不是用户输入
  }
}