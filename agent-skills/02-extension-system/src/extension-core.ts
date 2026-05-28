/**
 * 扩展系统 - 核心抽象
 *
 * 设计意图：依赖倒置 + 标准化接口 + 生命周期钩子
 */

// === 1. Tool抽象 ===
// 核心洞察：统一接口让核心循环不依赖具体实现

import type { z } from 'zod'

type Tool<TInput = unknown, TResult = unknown> = {
  name: string
  description: string
  inputSchema: z.ZodSchema<TInput>

  // 核心方法
  execute(args: TInput, context: ToolContext): Promise<ToolResult<TResult>>

  // 扩展能力（函数式配置，支持动态决策）
  isConcurrencySafe?(input: TInput): boolean
  canUse?(input: TInput, context: ToolContext): boolean
  hook?(input: TInput, context: ToolContext): Hook
}

type ToolContext = {
  abortController: AbortController
  getAppState: () => AppState
  setAppState: (updater: (prev: AppState) => AppState) => void
  messages: Message[]
  readFileState: Map<string, FileState>
}

type ToolResult<T> = {
  success: boolean
  data?: T
  error?: string
  metadata?: Record<string, unknown>
}

// 示例：FileReadTool
const FileReadTool: Tool<{ file_path: string }, string> = {
  name: 'Read',
  description: 'Read file contents',
  inputSchema: z.object({
    file_path: z.string()
  }),

  async execute({ file_path }, context) {
    const content = await readFile(file_path)
    return { success: true, data: content }
  },

  // 关键：动态决定是否并发安全
  isConcurrencySafe({ file_path }) {
    // 读取敏感文件不并发（避免竞态）
    const sensitive = ['/etc/passwd', '~/.ssh/']
    return !sensitive.some(p => file_path.includes(p))
  },

  // 关键：工具自己最清楚权限边界
  canUse({ file_path }, context) {
    const { additionalWorkingDirectories } = context.getAppState().toolPermissionContext
    return isInAllowedDirectory(file_path, additionalWorkingDirectories)
  }
}

// === 2. Command抽象 ===
// 核心洞察：slash命令提供标准化入口，简化用户交互

type Command = {
  name: string
  description: string
  type: 'prompt' | 'local' | 'dialog'

  // prompt类型：转换为prompt送入模型
  promptModifier?(args: string, context: CommandContext): string

  // local类型：直接执行，不走模型
  execute?(args: string, context: CommandContext): Promise<string>

  // dialog类型：打开交互对话框
  dialog?(args: string, context: CommandContext): Promise<void>
}

type CommandContext = {
  messages: Message[]
  tools: Tool[]
  getCwd(): string
}

// 示例：/commit命令
const CommitCommand: Command = {
  name: 'commit',
  description: 'Generate commit message from staged changes',
  type: 'prompt',

  promptModifier(args) {
    return `Analyze git diff --cached and generate a commit message.

Rules:
1. Follow conventional commits (feat/fix/refactor/docs/test)
2. Max 72 characters for title
3. Reference related issues if mentioned in diff
4. No jargon, clear and concise

${args ? `Additional context: ${args}` : ''}`
  }
}

// 示例：/clear命令（local类型）
const ClearCommand: Command = {
  name: 'clear',
  description: 'Clear conversation history',
  type: 'local',

  async execute(args, context) {
    context.messages.length = 0
    return 'Conversation cleared'
  }
}

// === 3. Skill抽象 ===
// 核心洞察：封装可复用工作流，避免重复prompt工程

type Skill = {
  name: string
  description: string
  whenToUse?: string  // 何时调用（给AI参考）

  // 生成prompt（可组合多个工具）
  getPromptForCommand(args: string, context: SkillContext): Promise<ContentBlock[]>
}

type SkillContext = {
  tools: Tool[]
  getCwd(): string
}

// 示例：simplify skill（组合多个Agent）
const SimplifySkill: Skill = {
  name: 'simplify',
  description: 'Review code for reuse, quality, efficiency',
  whenToUse: 'After making code changes, before committing',

  async getPromptForCommand(args) {
    return [
      { type: 'text', text: `# Simplify: Code Review

Review changed files for:
1. Code reuse (use existing utilities)
2. Code quality (no hacks, proper abstractions)
3. Efficiency (no redundant work, proper concurrency)

Launch 3 parallel agents to review, then fix all issues.

${args ? `Focus: ${args}` : ''}` }
    ]
  }
}

// === 4. Hooks抽象 ===
// 核心洞察：责任链模式，零侵入扩展

type HookEvent =
  | 'PreToolUse'
  | 'PostToolUse'
  | 'Stop'
  | 'SessionStart'
  | 'UserPromptSubmit'

type HookDefinition =
  | { type: 'command'; command: string; if?: string }
  | { type: 'prompt'; prompt: string; if?: string }
  | { type: 'callback'; callback: HookCallback; if?: string }

type HookCallback = (
  input: HookInput,
  toolUseID: string | null,
  abort: AbortSignal
) => Promise<HookOutput>

type HookInput = {
  tool_name?: string
  tool_input?: unknown
  messages?: Message[]
}

type HookOutput = {
  decision?: 'approve' | 'block'
  reason?: string
  additionalContext?: string
  updatedInput?: unknown
}

// Hook执行器
async function* executeHooks(
  event: HookEvent,
  input: HookInput,
  context: HookContext
): AsyncGenerator<HookOutput> {
  const hooks = getHooksForEvent(event)

  for (const hook of hooks) {
    // 检查条件
    if (hook.if && !evaluateCondition(hook.if, input)) {
      continue
    }

    // 执行hook
    let output: HookOutput

    if (hook.type === 'command') {
      // 执行shell命令
      const result = await execCommand(hook.command, input)
      output = parseHookOutput(result)
    } else if (hook.type === 'prompt') {
      // 注入prompt
      output = { additionalContext: hook.prompt }
    } else {
      // 程序化回调
      output = await hook.callback(input, null, context.abortSignal)
    }

    yield output

    // 如果hook阻塞，停止后续hook
    if (output.decision === 'block') {
      return
    }
  }
}

// 示例：PreToolUse hook（权限检查）
const PermissionHook: HookDefinition = {
  type: 'callback',
  async callback(input) {
    const { tool_name, tool_input } = input

    // 危险操作需要用户确认
    if (tool_name === 'Bash' && isDangerousCommand(tool_input.command)) {
      return {
        decision: 'block',
        reason: 'Dangerous command requires manual approval'
      }
    }

    return { decision: 'approve' }
  }
}

// === 5. 工具注册与查找 ===
// 核心洞察：注册表模式，运行时动态发现

class ToolRegistry {
  private tools: Map<string, Tool> = new Map()

  register(tool: Tool) {
    this.tools.set(tool.name, tool)
  }

  find(name: string): Tool | undefined {
    return this.tools.get(name)
  }

  findByPermission(context: ToolContext): Tool[] {
    return Array.from(this.tools.values()).filter(tool => {
      return !tool.canUse || tool.canUse({}, context)
    })
  }
}

// === 工具函数 ===

function isDangerousCommand(cmd: string): boolean {
  const dangerous = ['rm -rf', 'sudo', 'chmod 777', '> /etc/']
  return dangerous.some(d => cmd.includes(d))
}

function evaluateCondition(condition: string, input: HookInput): boolean {
  // 简化实现：支持 tool_name == "Bash" 等条件
  return eval(condition)
}