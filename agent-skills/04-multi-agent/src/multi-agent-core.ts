/**
 * 多Agent协调 - 核心实现
 *
 * 设计意图：三级隔离 + Fork共享Cache + 子Agent复用主循环
 */

// === 1. Agent定义 ===
type AgentDefinition = {
  agentType: string
  tools: string[] | ['*']  // ['*']表示继承父级工具池
  model: string | 'inherit'
  permissionMode?: 'bubble' | 'acceptEdits'
  maxTurns: number

  // Agent专属资源
  mcpServers?: MCPServerConfig[]
  skills?: string[]
  hooks?: HookDefinition[]
}

// === 2. 三级隔离实现 ===
async function* runAgent(config: {
  definition: AgentDefinition
  parentContext: ToolUseContext
  isAsync: boolean
  forkContextMessages?: Message[]
  allowedTools?: string[]
}): AsyncGenerator<Message> {
  const { definition, parentContext, isAsync, forkContextMessages, allowedTools } = config

  // === 隔离级别1：AbortController ===
  const abortController = isAsync
    ? new AbortController()         // 异步：独立生命周期
    : parentContext.abortController // 同步：共享父级

  // === 隔离级别2：AppState ===
  const agentGetAppState = () => {
    const parent = parentContext.getAppState()

    // 权限不继承：显式传递
    let permissions = parent.toolPermissionContext
    if (allowedTools !== undefined) {
      permissions = {
        ...permissions,
        alwaysAllowRules: {
          cliArg: permissions.alwaysAllowRules.cliArg,  // 保留CLI参数级
          session: [...allowedTools],                   // 替换session级
        }
      }
    }

    // 异步Agent：自动拒绝权限提示（无UI）
    if (isAsync && definition.permissionMode !== 'bubble') {
      permissions = {
        ...permissions,
        shouldAvoidPermissionPrompts: true
      }
    }

    return { ...parent, toolPermissionContext: permissions }
  }

  // === 隔离级别3：工具池 ===
  const resolvedTools = definition.tools[0] === '*'
    ? parentContext.options.tools  // 继承父级
    : filterTools(parentContext.options.tools, definition.tools)

  // === Agent专属MCP Server ===
  const { clients: mcpClients, tools: mcpTools, cleanup } =
    await initializeAgentMcpServers(definition, parentContext.options.mcpClients)

  const allTools = [...resolvedTools, ...mcpTools]

  // === 创建子Agent上下文 ===
  const agentContext: ToolUseContext = {
    ...parentContext,
    agentId: createAgentId(),
    agentType: definition.agentType,
    abortController,
    getAppState: agentGetAppState,
    options: {
      ...parentContext.options,
      tools: allTools,
      mcpClients,
      mainLoopModel: definition.model === 'inherit'
        ? parentContext.options.mainLoopModel
        : definition.model,
    },
    messages: forkContextMessages
      ? [...filterIncompleteToolCalls(forkContextMessages)]
      : [],
  }

  // === 执行SubagentStart hooks ===
  const additionalContexts: string[] = []
  for await (const hookResult of executeHooks('SubagentStart', agentContext)) {
    if (hookResult.additionalContext) {
      additionalContexts.push(hookResult.additionalContext)
    }
  }

  // === 运行子Agent（复用主循环！）===
  try {
    for await (const msg of query({
      messages: agentContext.messages,
      systemPrompt: await getAgentSystemPrompt(definition, agentContext),
      userContext: {},
      systemContext: {},
      canUseTool: parentContext.canUseTool,
      toolUseContext: agentContext,
      querySource: `agent:${definition.agentType}`,
      maxTurns: definition.maxTurns,
    })) {
      yield msg
    }
  } finally {
    // 清理Agent专属资源
    await cleanup()
    clearSessionHooks(agentContext.agentId)
    killShellTasksForAgent(agentContext.agentId)
  }
}

// === 3. Fork实现：共享Prompt Cache ===
function buildForkedMessages(
  directive: string,
  assistantMessage: Message
): Message[] {
  // 保留完整assistant消息（所有tool_use）
  const fullAssistant: Message = {
    ...assistantMessage,
    uuid: randomUUID(),
  }

  // 关键：所有tool_result用相同占位符
  const toolUseBlocks = assistantMessage.content.filter(c => c.type === 'tool_use')
  const toolResults = toolUseBlocks.map(tool => ({
    type: 'tool_result' as const,
    tool_use_id: tool.id,
    content: 'Fork started — processing in background',  // 统一占位符
  }))

  // 唯一不同：最后的directive text
  const userMessage: Message = {
    type: 'user',
    content: [
      ...toolResults,
      {
        type: 'text' as const,
        text: buildForkDirective(directive),
      },
    ],
  }

  return [fullAssistant, userMessage]
}

function buildForkDirective(directive: string): string {
  return `<fork_boilerplate>
You are a forked worker process. You are NOT the main agent.

RULES:
1. Do NOT spawn sub-agents — execute directly
2. Do NOT converse or ask questions
3. USE your tools directly: Bash, Read, Write, etc.
4. Stay strictly within your directive's scope
5. Report under 500 words

Output format:
  Scope: <your assigned scope>
  Result: <key findings>
  Files changed: <if modified>
</fork_boilerplate>

Directive: ${directive}`
}

// === 4. 递归Fork防护 ===
function isInForkChild(messages: Message[]): boolean {
  return messages.some(msg =>
    msg.type === 'user' &&
    msg.content.some(block =>
      block.type === 'text' &&
      block.text.includes('<fork_boilerplate>')
    )
  )
}

// === 5. Agent工厂方法 ===
class AgentFactory {
  private registry: Map<string, AgentDefinition> = new Map()

  register(definition: AgentDefinition) {
    this.registry.set(definition.agentType, definition)
  }

  async create(
    agentType: string,
    context: AgentCreationContext
  ): Promise<AsyncGenerator<Message>> {
    const definition = this.registry.get(agentType)
    if (!definition) {
      throw new Error(`Unknown agent type: ${agentType}`)
    }

    // Fork路径
    if (!agentType && context.forkDirective) {
      return this.createForkAgent(context)
    }

    // 标准Agent
    return runAgent({
      definition,
      parentContext: context.parentContext,
      isAsync: context.isAsync,
      forkContextMessages: context.forkContextMessages,
      allowedTools: context.allowedTools,
    })
  }

  private async* createForkAgent(context: AgentCreationContext): AsyncGenerator<Message> {
    // Fork使用特殊的Agent定义
    const forkDefinition: AgentDefinition = {
      agentType: 'fork',
      tools: ['*'],  // 继承父级工具池
      model: 'inherit',
      permissionMode: 'bubble',
      maxTurns: 200,
    }

    yield* runAgent({
      definition: forkDefinition,
      parentContext: context.parentContext,
      isAsync: true,
      forkContextMessages: context.forkContextMessages,
    })
  }
}

// === 工具函数 ===

function filterTools(tools: Tool[], whitelist: string[]): Tool[] {
  return tools.filter(t => whitelist.includes(t.name))
}

function filterIncompleteToolCalls(messages: Message[]): Message[] {
  // 移除无tool_result的tool_use，避免API错误
  const toolUseIds = new Set<string>()

  for (const msg of messages) {
    if (msg.type === 'user') {
      msg.content
        .filter(c => c.type === 'tool_result')
        .forEach(c => toolUseIds.add(c.tool_use_id))
    }
  }

  return messages.filter(msg => {
    if (msg.type === 'assistant') {
      const toolUses = msg.content.filter(c => c.type === 'tool_use')
      return toolUses.every(t => toolUseIds.has(t.id))
    }
    return true
  })
}

function createAgentId(): string {
  return `agent_${randomUUID()}`
}

// === 类型定义 ===

type AgentCreationContext = {
  parentContext: ToolUseContext
  isAsync: boolean
  forkDirective?: string
  forkContextMessages?: Message[]
  allowedTools?: string[]
}