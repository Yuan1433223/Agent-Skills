# 记忆系统

## 设计动因

**问题**：Agent每次对话从零开始，无法利用历史经验和知识积累。

**解决**：三层记忆体系 + 预取隐藏延迟 + Token预算控制。

**价值**：长期记忆 + 实时响应 + 自主知识积累。

## 核心设计

### 1. 三层记忆：Working / Episodic / Semantic

**为何设计**：不同记忆有不同的时效性和重要性，统一存储无法平衡响应速度和知识深度。

```
Working Memory（工作记忆）
  ├─ 内容：当前对话、工作目录MEMORY.md
  ├─ 特点：实时更新、高相关性
  └─ 淘汰：永不淘汰

Episodic Memory（情景记忆）
  ├─ 内容：历史会话摘要、关键决策
  ├─ 特点：会话结束压缩存储
  └─ 淘汰：LRU + 相关性

Semantic Memory（语义记忆）
  ├─ 内容：长期知识库、最佳实践
  ├─ 特点：跨项目复用
  └─ 淘汰：LRU + 相关性
```

**关键洞察**：
- **Working**：当前任务必需，永不淘汰
- **Episodic**：历史经验，相关性决定是否保留
- **Semantic**：长期知识，访问频率决定优先级

### 2. 预取隐藏延迟：并发IO

**为何设计**：文件IO是毫秒级，模型推理是秒级，并发执行可隐藏延迟。

```typescript
// 错误做法：串行执行
const memories = await loadMemories()  // 100ms
for await (const msg of callModel()) { ... }  // 5-30s
// 总延迟：100ms + 5-30s

// 正确做法：并发执行
const prefetch = startMemoryPrefetch()  // 立即返回
for await (const msg of callModel()) { ... }  // 5-30s
const memories = await prefetch.promise  // 几乎0ms（已settled）
// 总延迟：5-30s（隐藏了100ms）
```

**实现**：
```typescript
using prefetch = startRelevantMemoryPrefetch(messages, context)
// ... 模型推理 ...
const memories = await prefetch.promise
```

**价值**：用CPU时间隐藏IO延迟，用户无感知。

### 3. Token预算控制：硬约束

**为何设计**：记忆无限膨胀会挤占对话空间，必须有预算硬约束。

```typescript
// 预算分配：15%给记忆
const memoryBudget = Math.floor(maxTokens * 0.15)

// 注入策略：按相关性排序
const sorted = sortByRelevance(memories)
let usedTokens = 0
const injected = []

for (const memory of sorted) {
  if (usedTokens + memory.tokens > memoryBudget) break
  injected.push(memory)
  usedTokens += memory.tokens
}
```

**关键洞察**：
- **硬约束**：超过预算立即停止，不妥协
- **相关性优先**：只注入最相关的记忆
- **透明注入**：告知模型哪些是记忆，哪些是对话

### 4. 相关性计算：多因子融合

**为何设计**：单一因子（如关键词匹配）准确性不足，需要多因子融合。

```typescript
function calculateRelevance(memory: Memory, context: QueryContext): number {
  return (
    keywordMatch(context.query, memory) * 0.4 +      // 关键词
    semanticSimilarity(context.query, memory) * 0.3 + // 语义相似度
    recencyBoost(memory.lastAccess) * 0.2 +           // 时间衰减
    accessFrequency(memory.path) * 0.1                // 访问频率
  )
}
```

**各因子权重**：
- **关键词匹配**：快速过滤，准确但不全面
- **语义相似度**：理解意图，覆盖同义词
- **时间衰减**：最近访问更重要
- **访问频率**：高频访问说明重要

### 5. 动态淘汰：LRU + 相关性

**为何设计**：固定淘汰策略（如纯LRU）会淘汰重要但冷门的记忆。

```typescript
function shouldEvict(newMemory: Memory, existing: Memory[]): boolean {
  // Working memory不淘汰
  const candidates = existing.filter(m => m.layer !== 'working')

  // 找到最不重要的记忆
  const victim = candidates.sort((a, b) => {
    // 先按相关性，再按访问时间
    if (a.relevance !== b.relevance) return a.relevance - b.relevance
    return a.lastAccess - b.lastAccess
  })[0]

  // 新记忆更重要才淘汰
  return victim && victim.relevance < newMemory.relevance
}
```

**关键洞察**：
- **Working不淘汰**：当前任务必需
- **混合策略**：相关性为主，LRU为辅
- **比较淘汰**：新记忆更重要才淘汰旧的

### 6. 嵌套记忆：递归引用

**为何设计**：MEMORY.md可以引用其他记忆文件，形成知识网络。

```typescript
async function loadNestedMemory(
  path: string,
  loaded: Set<string>,
  depth: number = 0
): Promise<Memory[]> {
  // 防止无限递归
  if (depth > 3 || loaded.has(path)) return []

  loaded.add(path)
  const content = await readFile(path)
  const references = extractMemoryReferences(content)

  // 递归加载
  const nested = await Promise.all(
    references.map(ref => loadNestedMemory(ref, loaded, depth + 1))
  )

  return [{ path, content }, ...nested.flat()]
}
```

**价值**：
- **知识复用**：一个MEMORY.md引用通用知识
- **组织灵活**：按模块、按项目组织记忆
- **深度限制**：避免无限递归

### 7. 记忆更新：触发式同步

**为何设计**：记忆文件修改后，需要及时更新索引，而非等到下次加载。

```typescript
async function onMemoryFileChange(path: string, content: string) {
  // 提取摘要和关键词
  const summary = await summarizeContent(content)
  const keywords = extractKeywords(content)

  // 更新索引
  await updateMemoryIndex({
    path,
    summary,
    keywords,
    lastModified: Date.now(),
    tokenCount: estimateTokens(content)
  })

  // 通知订阅者
  notifySubscribers({ type: 'memory_updated', path })
}
```

**价值**：
- **实时性**：修改立即生效
- **通知机制**：其他组件可订阅更新

## 设计模式

| 模式 | 应用 | 价值 |
|---|---|---|
| 策略模式 | 淘汰策略 | 灵活切换 |
| 观察者 | 文件变更通知 | 解耦组件 |
| 代理模式 | 预取Promise | 隐藏延迟 |
| 组合模式 | 嵌套记忆 | 知识网络 |

## 源码跳转

- @src/memory-system-core.ts 核心实现
- @utils/attachments.ts:301-614 预取实现
- @memdir/ MEMORY.md管理

## 可复用经验

1. **三层分离**：Working/Episodic/Semantic，不同生命周期和淘汰策略
2. **预取隐藏延迟**：CPU密集任务期间并发IO
3. **Token硬约束**：预算固定，相关性排序注入
4. **多因子相关性**：关键词+语义+时间+频率
5. **混合淘汰**：相关性为主，LRU为辅
6. **嵌套引用**：递归加载，深度限制
7. **触发式更新**：文件变更立即同步索引