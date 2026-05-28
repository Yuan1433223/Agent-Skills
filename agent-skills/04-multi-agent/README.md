# 多Agent协调

## 设计动因

**问题**：复杂任务需要分解和并行，单Agent串行执行效率低。

**解决**：三级隔离 + Fork共享Cache + 子Agent也是完整Agent。

**价值**：高效并行 + 安全隔离 + Prompt Cache共享降低成本。

## 核心设计

### 1. 三级隔离：生命周期与状态隔离

**为何设计**：不同任务有不同的隔离需求，一刀切要么过度隔离（性能差），要么隔离不足（安全问题）。

```typescript
type AgentIsolation =
  | 'sync'    // 同步：共享生命周期，适合协调者
  | 'async'   // 异步：完全独立，适合后台任务
  | 'fork'    // Fork：继承历史但独立运行，适合并行子任务
```

| 隔离级别 | AbortController | AppState | 权限继承 | 适用场景 |
|---|---|---|---|---|
| Sync | 共享父级 | 共享 | 完全继承 | 协调者、阻塞任务 |
| Async | 独立创建 | 隔离 | 显式传递 | 后台任务、并行工作 |
| Fork | 独立创建 | 隔离 | 显式传递 | 子任务拆解、并行探索 |

**关键洞察**：
- **同步Agent**：父级中断，子Agent也中断；适合协调者
- **异步Agent**：父级完成，子Agent可继续；适合后台监控
- **Fork Agent**：继承完整历史，独立运行；适合并行拆解

### 2. Fork共享Prompt Cache：降低成本

**为何设计**：并行拆解N个子任务，传统方式N倍API成本；Fork让N个子任务共享Cache。

**传统方式**：
```
父Agent → 子任务1 → API调用（100k tokens输入）
父Agent → 子任务2 → API调用（100k tokens输入）
父Agent → 子任务3 → API调用（100k tokens输入）
总成本：300k input tokens
```

**Fork方式**：
```typescript
// 构造Fork消息：前N-1个block完全相同
const forkMessages = buildForkedMessages(directive, lastAssistantMsg)

function buildForkedMessages(directive, assistantMsg) {
  // 所有tool_result用相同占位符
  const toolResults = assistantMsg.toolUses.map(tool => ({
    type: 'tool_result',
    content: 'Fork started — processing in background'  // 统一
  }))

  // 唯一不同：最后的directive text
  return [
    assistantMsg,  // 完整assistant消息
    {
      content: [...toolResults, { type: 'text', text: directive }]
    }
  ]
}
```

**结果**：
```
Fork child 1: 共享prefix（90k cached） + 独立directive（10k）= 10k input tokens
Fork child 2: 共享prefix（90k cached） + 独立directive（10k）= 10k input tokens
Fork child 3: 共享prefix（90k cached） + 独立directive（10k）= 10k input tokens
总成本：30k input tokens（降低90%）
```

### 3. 权限不继承：安全边界

**为何设计**：防止父Agent的权限审批泄漏到子Agent，导致权限提升。

```typescript
// 错误做法：继承所有权限
const childContext = {
  ...parentContext,
  permissions: parentContext.permissions  // 危险！
}

// 正确做法：显式传递，白名单控制
const childContext = {
  ...parentContext,
  permissions: {
    // 只保留CLI参数级权限（来自用户明确授权）
    cliArg: parentContext.permissions.cliArg,
    // Session级权限由调用者显式指定
    session: allowedTools  // ['Read', 'Bash'] 而非 ['*']
  }
}
```

**价值**：
- 父Agent审批"写文件"→ 子Agent默认无此权限
- 需要时显式传递，审计可追溯

### 4. 子Agent也是完整Agent

**为何设计**：避免为子Agent写特殊逻辑，复用整个Agent框架。

```typescript
async function* runAgent(config: AgentConfig) {
  // 子Agent也运行query循环
  for await (const msg of query({
    messages: config.messages,
    systemPrompt: config.systemPrompt,
    tools: config.tools,
    toolUseContext: config.context
  })) {
    yield msg  // 冒泡到父Agent
  }
}
```

**关键洞察**：
- 子Agent和父Agent用相同推理循环
- 只是上下文（tools, permissions, abortController）不同
- 架构统一，降低复杂度

### 5. Agent专属MCP Server：能力隔离

**为何设计**：每个Agent可能有专属工具，生命周期跟随Agent。

```typescript
async function initializeAgentMcpServers(agentDef, parentClients) {
  const agentClients = []

  for (const server of agentDef.mcpServers) {
    const client = await connectToServer(server)
    agentClients.push(client)
  }

  // 返回合并后的clients（父级 + Agent专属）
  return {
    clients: [...parentClients, ...agentClients],
    cleanup: () => agentClients.forEach(c => c.cleanup())
  }
}
```

**价值**：
- Agent A可以用数据库MCP
- Agent B可以用Slack MCP
- 互不干扰，隔离安全

## 设计模式

| 模式 | 应用 | 价值 |
|---|---|---|
| 工厂方法 | Agent创建 | 统一创建逻辑 |
| 代理模式 | Fork共享Cache | 降低成本 |
| 组合模式 | 子Agent嵌套 | 灵活编排 |
| 观察者 | Agent生命周期 | 清理资源 |

## 源码跳转

- @src/multi-agent-core.ts 核心逻辑
- @tools/AgentTool/runAgent.ts:248-860 完整实现
- @tools/AgentTool/forkSubagent.ts:107-169 Fork Cache共享
- @utils/forkedAgent.ts 上下文创建

## 可复用经验

1. **三级隔离**：Sync/Async/Fork，按需选择，避免过度隔离或隔离不足
2. **Prompt Cache共享**：相同prefix不同suffix，降低并行成本
3. **权限显式传递**：不继承session权限，防止权限提升
4. **子Agent复用主循环**：架构统一，降低复杂度
5. **Agent专属资源**：MCP Server、Hooks等生命周期跟随Agent