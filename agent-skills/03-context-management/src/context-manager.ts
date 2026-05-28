/**
 * 上下文管理 - 核心实现
 *
 * 设计意图：Token预算感知 + 自动压缩 + 自愈优先于报错
 */

// === 1. Token预算管理 ===
// 核心洞察：引导模型自主决策，而非硬截断

type TokenBudget = {
  total: number      // 总预算
  used: number       // 已用
  remaining: number  // 剩余
}

function checkTokenBudget(
  budget: TokenBudget,
  outputTokens: number
): BudgetDecision {
  const pct = (outputTokens / budget.total) * 100

  // 高水位：建议停止
  if (pct >= 90) {
    return {
      action: 'stop',
      reason: 'Token budget nearly exhausted',
      completionEvent: {
        pct,
        diminishingReturns: pct < 95
      }
    }
  }

  // 中水位：注入引导消息
  if (pct >= 75) {
    return {
      action: 'continue',
      nudgeMessage: `Token budget at ${Math.round(pct)}%.
Wrap up current work or continue if critical tasks remain.
Be concise in responses.`
    }
  }

  // 低水位：继续
  return { action: 'continue' }
}

// === 2. 自愈机制 ===
// 核心洞察：三级降级，尽最大努力恢复

async function handlePromptTooLong(
  messages: Message[],
  context: RecoveryContext
): Promise<RecoveryResult> {
  // 第一层：context-collapse drain（保留粒度）
  const collapseResult = await tryCollapseDrain(messages)
  if (collapseResult.success) {
    return {
      recovered: true,
      messages: collapseResult.messages,
      strategy: 'collapse_drain',
      tokensSaved: collapseResult.tokensSaved
    }
  }

  // 第二层：reactive compact（全量摘要）
  const compactResult = await tryCompact(messages, context)
  if (compactResult.success) {
    return {
      recovered: true,
      messages: compactResult.messages,
      strategy: 'compact',
      tokensSaved: compactResult.tokensSaved,
      summary: compactResult.summary
    }
  }

  // 第三层：失败，返回错误
  return {
    recovered: false,
    error: 'Unable to reduce context size'
  }
}

async function handleMaxOutputTokens(
  messages: Message[],
  assistantMessages: Message[],
  retryCount: number
): Promise<RecoveryResult> {
  // 最多3次自愈
  if (retryCount >= 3) {
    return { recovered: false, error: 'Max output tokens recovery exhausted' }
  }

  // 注入恢复消息，让模型"续写"
  const recoveryMessage: Message = {
    type: 'user',
    content: `Output token limit hit. Resume directly — no apology, no recap.
Pick up mid-thought if that is where the cut happened.
Break remaining work into smaller pieces.`,
    isMeta: true  // 关键：标记为系统注入
  }

  return {
    recovered: true,
    messages: [...messages, ...assistantMessages, recoveryMessage],
    strategy: 'output_recovery',
    retryCount: retryCount + 1
  }
}

// === 3. 自动压缩 ===
// 核心洞察：主动管理，在溢出前行动

async function checkAndCompact(
  messages: Message[],
  context: CompactContext
): Promise<CompactResult | null> {
  const tokenCount = estimateTokens(messages)
  const threshold = getThresholdForModel(context.model)

  // 未达水位线，无需压缩
  if (tokenCount < threshold * 0.8) {
    return null
  }

  // 启动独立的compact agent
  const compacted = await runCompactAgent({
    messages,
    model: 'haiku',  // 用小模型做压缩，降低成本
    maxOutputTokens: 4000
  })

  // 构造压缩后的消息
  const result: CompactResult = {
    messages: [
      // 摘要消息
      {
        type: 'system',
        subtype: 'compact_boundary',
        content: compacted.summary,
        tokenCount: estimateTokens(compacted.summary)
      },
      // 保留尾部消息
      ...messages.slice(-10)
    ],
    tokensBefore: tokenCount,
    tokensAfter: estimateTokens(compacted.summary) + estimateTokens(messages.slice(-10)),
    summary: compacted.summary
  }

  return result
}

// === 4. Compact Agent实现 ===
// 核心洞察：用独立agent做摘要，避免污染主对话

async function runCompactAgent(params: {
  messages: Message[]
  model: string
  maxOutputTokens: number
}): Promise<{ summary: string }> {
  const prompt = `Summarize the conversation above.

Rules:
1. Preserve key decisions and their reasons
2. Keep file paths and code snippets only if critical
3. Note any errors encountered and how they were resolved
4. Maximum 500 words

Format:
## Goal
<what the user wanted to accomplish>

## Actions Taken
<key steps and tools used>

## Results
<current state and outcomes>

## Pending Work
<what remains to be done>`

  // 调用独立的query循环（会话隔离）
  const result = await query({
    messages: params.messages,
    systemPrompt: prompt,
    model: params.model,
    maxOutputTokens: params.maxOutputTokens,
    querySource: 'compact'  // 标记来源，避免递归压缩
  })

  return { summary: result.text }
}

// === 5. Context Collapse ===
// 核心洞察：保留粒度的压缩，比全量摘要损失小

async function tryCollapseDrain(
  messages: Message[]
): Promise<{ success: boolean; messages?: Message[]; tokensSaved?: number }> {
  // 找出可折叠的消息组
  const collapsible = findCollapsibleGroups(messages)

  if (collapsible.length === 0) {
    return { success: false }
  }

  // 执行折叠
  let tokensSaved = 0
  const collapsed: Message[] = []

  for (const group of collapsible) {
    // 用一行摘要替代多行输出
    const summary = summarizeGroup(group)
    tokensSaved += estimateTokens(group) - estimateTokens(summary)
    collapsed.push(summary)
  }

  return {
    success: true,
    messages: replaceGroups(messages, collapsible, collapsed),
    tokensSaved
  }
}

function findCollapsibleGroups(messages: Message[]): Message[][] {
  // 识别模式：连续的相似工具调用
  // 例如：连续的Read操作、连续的Bash输出
  const groups: Message[][] = []
  let currentGroup: Message[] = []

  for (const msg of messages) {
    if (isCollapsible(msg)) {
      currentGroup.push(msg)
    } else {
      if (currentGroup.length > 3) {
        groups.push(currentGroup)
      }
      currentGroup = []
    }
  }

  return groups
}

// === 6. Token估算 ===
// 核心洞察：预估而非精确计数，快速决策

function estimateTokens(messages: Message[]): number {
  // 简化实现：字符数 / 4（经验值）
  const text = messages.map(m => JSON.stringify(m)).join('')
  return Math.ceil(text.length / 4)
}

// === 工具函数 ===

type BudgetDecision = {
  action: 'continue' | 'stop'
  nudgeMessage?: string
  reason?: string
  completionEvent?: {
    pct: number
    diminishingReturns: boolean
  }
}

type RecoveryResult = {
  recovered: boolean
  messages?: Message[]
  error?: string
  strategy?: string
  tokensSaved?: number
  summary?: string
  retryCount?: number
}

type CompactResult = {
  messages: Message[]
  tokensBefore: number
  tokensAfter: number
  summary: string
}

function isCollapsible(msg: Message): boolean {
  // 简化：工具输出可折叠
  return msg.type === 'user' && 'tool_result' in msg
}

function summarizeGroup(group: Message[]): Message {
  // 简化：保留首个和末尾，中间用省略号
  return {
    type: 'system',
    content: `[${group.length} similar operations collapsed]`,
    isMeta: true
  }
}

function replaceGroups(
  messages: Message[],
  groups: Message[][],
  collapsed: Message[]
): Message[] {
  // 简化实现
  return messages.map(msg => {
    for (let i = 0; i < groups.length; i++) {
      if (groups[i].includes(msg)) {
        return collapsed[i]
      }
    }
    return msg
  })
}