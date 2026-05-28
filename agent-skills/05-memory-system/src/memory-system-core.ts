/**
 * 记忆系统 - 核心实现
 *
 * 设计意图：三层记忆 + 预取隐藏延迟 + Token硬约束 + 动态淘汰
 */

// === 1. 三层记忆类型 ===
type MemoryLayer = 'working' | 'episodic' | 'semantic'

type Memory = {
  path: string
  content: string
  layer: MemoryLayer
  relevance: number      // 0-1 相关性分数
  lastAccess: number     // Unix timestamp
  accessCount: number    // 访问次数
  tokenCount: number
  summary?: string
  keywords?: string[]
}

// === 2. 记忆预取器 ===
// 核心洞察：并发IO，用模型推理时间隐藏延迟

class MemoryPrefetcher {
  private cache: Map<string, Promise<Memory[]>> = new Map()

  startRelevantMemoryPrefetch(
    messages: Message[],
    context: QueryContext
  ): MemoryPrefetch {
    // 分析查询意图
    const signals = extractSignals(messages)

    // 并发查找三层记忆
    const pending: Promise<Memory[]>[] = [
      this.loadWorkingMemory(signals, context),
      this.loadEpisodicMemory(signals, context),
      this.loadSemanticMemory(signals, context),
    ]

    const promise = Promise.all(pending).then(flatten)

    return {
      promise,
      settledAt: null,
      consumed: false,
    }
  }

  private async loadWorkingMemory(
    signals: Signal[],
    context: QueryContext
  ): Promise<Memory[]> {
    const memories: Memory[] = []

    // 当前目录MEMORY.md
    const cwdMemory = await this.loadMemoryFile(join(context.cwd, 'MEMORY.md'))
    if (cwdMemory) memories.push(cwdMemory)

    // 相关目录MEMORY.md
    for (const dir of context.additionalWorkingDirectories) {
      const memory = await this.loadMemoryFile(join(dir, 'MEMORY.md'))
      if (memory) memories.push(memory)
    }

    return this.filterByRelevance(memories, signals)
  }

  private async loadEpisodicMemory(
    signals: Signal[],
    context: QueryContext
  ): Promise<Memory[]> {
    // 最近N个会话的摘要
    const sessions = await loadRecentSessionSummaries(limit: 5)

    const memories = sessions.map(session => ({
      path: session.summaryPath,
      content: session.summary,
      layer: 'episodic' as const,
      relevance: 0,
      lastAccess: session.endTime,
      accessCount: 1,
      tokenCount: estimateTokens(session.summary),
    }))

    return this.filterByRelevance(memories, signals)
  }

  private async loadSemanticMemory(
    signals: Signal[],
    context: QueryContext
  ): Promise<Memory[]> {
    // 全局知识库（如最佳实践、常见模式）
    const knowledgeBase = await loadGlobalKnowledgeBase()

    return this.filterByRelevance(knowledgeBase, signals)
  }

  private async loadMemoryFile(path: string): Promise<Memory | null> {
    if (!existsSync(path)) return null

    const content = await readFile(path, 'utf-8')
    const nested = await this.loadNestedMemories(content, new Set([path]))

    return {
      path,
      content: [content, ...nested.map(n => n.content)].join('\n\n'),
      layer: 'working',
      relevance: 1.0,
      lastAccess: Date.now(),
      accessCount: 1,
      tokenCount: estimateTokens(content),
    }
  }

  private async loadNestedMemories(
    content: string,
    loaded: Set<string>,
    depth: number = 0
  ): Promise<Memory[]> {
    if (depth > 3) return []

    const references = extractMemoryReferences(content)
    const nested: Memory[] = []

    for (const ref of references) {
      if (loaded.has(ref)) continue
      loaded.add(ref)

      const memory = await this.loadMemoryFile(ref)
      if (memory) {
        nested.push(memory)
        // 递归加载
        const deeper = await this.loadNestedMemories(memory.content, loaded, depth + 1)
        nested.push(...deeper)
      }
    }

    return nested
  }

  private filterByRelevance(memories: Memory[], signals: Signal[]): Memory[] {
    return memories
      .map(m => ({
        ...m,
        relevance: calculateRelevance(m, signals),
      }))
      .filter(m => m.relevance > 0.3)  // 相关性阈值
  }
}

// === 3. Token预算注入 ===
// 核心洞察：硬约束，相关性排序，透明标记

function injectMemoriesToContext(
  memories: Memory[],
  context: InjectionContext
): InjectionResult {
  // 预算分配：15%给记忆
  const budget = Math.floor(context.maxTokens * 0.15)
  let usedTokens = 0
  const injected: Memory[] = []

  // 按相关性排序
  const sorted = sortByRelevance(memories)

  for (const memory of sorted) {
    if (usedTokens + memory.tokenCount > budget) break

    injected.push(memory)
    usedTokens += memory.tokenCount
  }

  // 构造context内容
  const memoryContext = injected.map(m =>
    `<memory file="${m.path}" layer="${m.layer}" relevance="${m.relevance.toFixed(2)}">
${m.content}
</memory>`
  ).join('\n\n')

  return {
    context: memoryContext,
    injectedCount: injected.length,
    usedTokens,
    budget,
  }
}

// === 4. 相关性计算 ===
// 核心洞察：多因子融合，权重可调

function calculateRelevance(memory: Memory, signals: Signal[]): number {
  const query = signals.map(s => s.text).join(' ')

  return (
    keywordMatch(query, memory.content) * 0.4 +
    semanticSimilarity(query, memory.summary || memory.content) * 0.3 +
    recencyBoost(memory.lastAccess) * 0.2 +
    accessFrequencyBoost(memory.accessCount) * 0.1
  )
}

function keywordMatch(query: string, content: string): number {
  const queryWords = new Set(query.toLowerCase().split(/\s+/))
  const contentWords = new Set(content.toLowerCase().split(/\s+/))

  const intersection = [...queryWords].filter(w => contentWords.has(w))
  return intersection.length / queryWords.size
}

function semanticSimilarity(query: string, content: string): number {
  // 简化实现：实际应调用embedding API
  return 0.5
}

function recencyBoost(lastAccess: number): number {
  const age = Date.now() - lastAccess
  const days = age / (1000 * 60 * 60 * 24)

  // 指数衰减
  return Math.exp(-days / 7)  // 7天半衰期
}

function accessFrequencyBoost(count: number): number {
  // 对数增长
  return Math.log(count + 1) / Math.log(10)  // 10次访问达到1.0
}

// === 5. 动态淘汰 ===
// 核心洞察：Working不淘汰，相关性为主LRU为辅

class MemoryEvictor {
  private maxSize: number
  private currentSize: number = 0
  private memories: Memory[] = []

  add(memory: Memory): boolean {
    // 容量足够，直接添加
    if (this.currentSize + memory.tokenCount <= this.maxSize) {
      this.memories.push(memory)
      this.currentSize += memory.tokenCount
      return true
    }

    // 需要淘汰
    const victim = this.findVictim(memory)
    if (!victim) return false

    // 淘汰victim
    this.memories = this.memories.filter(m => m !== victim)
    this.currentSize -= victim.tokenCount

    // 添加新记忆
    this.memories.push(memory)
    this.currentSize += memory.tokenCount
    return true
  }

  private findVictim(newMemory: Memory): Memory | null {
    // Working memory不淘汰
    const candidates = this.memories.filter(m => m.layer !== 'working')

    if (candidates.length === 0) return null

    // 相关性为主，LRU为辅
    candidates.sort((a, b) => {
      if (a.relevance !== b.relevance) return a.relevance - b.relevance
      return a.lastAccess - b.lastAccess
    })

    const victim = candidates[0]

    // 新记忆更重要才淘汰
    return victim.relevance < newMemory.relevance ? victim : null
  }
}

// === 6. 记忆更新通知 ===
// 核心洞察：触发式同步，通知订阅者

class MemoryUpdateNotifier {
  private subscribers: Map<string, Set<(event: MemoryEvent) => void>> = new Map()

  subscribe(path: string, callback: (event: MemoryEvent) => void): () => void {
    if (!this.subscribers.has(path)) {
      this.subscribers.set(path, new Set())
    }
    this.subscribers.get(path)!.add(callback)

    // 返回取消订阅函数
    return () => {
      this.subscribers.get(path)?.delete(callback)
    }
  }

  async notify(path: string, content: string): Promise<void> {
    // 更新索引
    await this.updateIndex(path, content)

    // 通知订阅者
    const event: MemoryEvent = {
      type: 'memory_updated',
      path,
      timestamp: Date.now(),
    }

    this.subscribers.get(path)?.forEach(cb => cb(event))
  }

  private async updateIndex(path: string, content: string): Promise<void> {
    const summary = await summarizeContent(content)
    const keywords = extractKeywords(content)

    await writeIndex({
      path,
      summary,
      keywords,
      lastModified: Date.now(),
      tokenCount: estimateTokens(content),
    })
  }
}

// === 工具函数和类型 ===

type MemoryPrefetch = {
  promise: Promise<Memory[]>
  settledAt: number | null
  consumed: boolean
}

type Signal = {
  type: 'keyword' | 'entity' | 'intent'
  text: string
}

function extractSignals(messages: Message[]): Signal[] {
  // 简化：从最近消息提取关键词
  const text = messages.slice(-5).map(m => m.content).join(' ')
  return text.split(/\s+/).map(word => ({ type: 'keyword', text: word }))
}

function extractMemoryReferences(content: string): string[] {
  // 简化：提取 [[memory:path]] 格式的引用
  const regex = /\[\[memory:([^\]]+)\]\]/g
  const matches: string[] = []
  let match

  while ((match = regex.exec(content)) !== null) {
    matches.push(match[1])
  }

  return matches
}

function sortByRelevance(memories: Memory[]): Memory[] {
  return [...memories].sort((a, b) => b.relevance - a.relevance)
}

function estimateTokens(content: string): number {
  return Math.ceil(content.length / 4)
}

async function summarizeContent(content: string): Promise<string> {
  // 简化：实际应调用LLM
  return content.slice(0, 200)
}

function extractKeywords(content: string): string[] {
  // 简化：提取高频词
  const words = content.toLowerCase().split(/\s+/)
  const freq = new Map<string, number>()

  words.forEach(w => freq.set(w, (freq.get(w) || 0) + 1))

  return [...freq.entries()]
    .sort((a, b) => b[1] - a[1])
    .slice(0, 10)
    .map(([word]) => word)
}