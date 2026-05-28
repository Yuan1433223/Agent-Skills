# 扩展系统

## 设计动因

**问题**：硬编码功能无法适应多样化场景，扩展性差，用户无法自定义能力。

**解决**：Command抽象 + Tool统一接口 + Skill标准化 = 三层扩展能力。

**价值**：用户可自定义命令、工具、技能，形成生态闭环，无需修改核心代码。

## 三层扩展架构

```
用户输入 → Command解析
    ├─ Slash Command（/commit, /review）
    │  └─ 标准化入口，扩展用户交互
    │
    ├─ Tool抽象
    │  ├─ 统一接口（name, schema, execute）
    │  ├─ 权限控制（canUse）
    │  └─ 并发安全（isConcurrencySafe）
    │
    └─ Skill封装
       ├─ 可组合的能力单元
       └─ 预定义的工作流
```

## 核心设计

### 1. Command抽象：用户交互扩展

**为何设计**：slash命令提供标准化入口，用户无需记忆工具参数。

**解决问题**：工具调用复杂，用户需要了解细节；命令简化交互。

```typescript
type Command = {
  name: string
  description: string
  type: 'prompt' | 'local' | 'dialog'

  // prompt类型：转换为prompt送入模型
  promptModifier?(args: string): string

  // local类型：直接执行，不走模型
  execute?(args: string): Promise<string>
}

// 示例：/commit命令
const commitCommand = {
  name: 'commit',
  type: 'prompt',
  promptModifier: () => `Analyze staged changes and generate a commit message.
Rules:
1. Follow conventional commits
2. Max 72 chars
3. No jargon`
}
```

**价值**：
- 用户输入`/commit` → 模型收到标准化prompt
- 新命令只需定义prompt模板，无需写执行逻辑
- 50+内置命令覆盖常见场景

### 2. Tool抽象：能力单元标准化

**为何设计**：统一的工具接口让核心循环不依赖具体实现，实现依赖倒置。

**解决问题**：每个工具实现不同，难以统一调度、权限检查、并发控制。

```typescript
type Tool = {
  name: string
  description: string
  inputSchema: ZodSchema  // 输入验证

  // 核心方法
  execute(args, context): Promise<Result>

  // 扩展能力
  isConcurrencySafe?(input): boolean  // 并发控制
  canUse?(context): boolean           // 权限检查
  hook?(context): Hook                // 生命周期钩子
}
```

**关键设计决策**：

1. **inputSchema为何用Zod？**
   - 运行时验证 + TypeScript类型推导
   - 一份定义，验证和类型共享

2. **isConcurrencySafe为何是函数而非属性？**
   - Read('敏感文件') → 不安全
   - Read('公开文件') → 安全
   - **依赖输入动态决定**

3. **canUse为何在Tool定义而非全局？**
   - FileEdit('/etc/passwd') → 拒绝
   - FileEdit('/tmp/test') → 允许
   - **工具自己最清楚权限边界**

### 3. Skill封装：可复用能力单元

**为何设计**：Tool是原子操作，Skill是可组合的工作流，减少重复prompt工程。

**解决问题**：常见任务每次重新prompt，效率低，结果不稳定。

```typescript
type Skill = {
  name: string
  description: string
  whenToUse: string  // 何时调用

  // 生成prompt（可组合多个工具）
  getPromptForCommand(args): Promise<Content[]>
}

// 示例：simplify skill
const simplifySkill = {
  name: 'simplify',
  getPromptForCommand: () => [
    { type: 'text', text: 'Review code for reuse, quality, efficiency.' },
    { type: 'text', text: 'Launch 3 parallel agents: CodeReuse, Quality, Efficiency' },
    { type: 'text', text: 'Fix all issues found.' }
  ]
}
```

**价值**：
- 封装最佳实践（simplify skill = 3个并行Agent + 自动修复）
- 用户输入`/simplify` → 完整工作流
- Skill可引用Tool，形成层级复用

### 4. Hooks：生命周期扩展

**为何设计**：在不修改核心代码的前提下插入权限、日志、通知等横切逻辑。

**解决问题**：权限检查散落各处，难以维护；新增切面需改多处。

```typescript
type HookEvent =
  | 'PreToolUse'        // 工具执行前（权限检查）
  | 'PostToolUse'       // 工具执行后（日志、通知）
  | 'Stop'              // Agent停止时（清理资源）
  | 'SessionStart'      // 会话开始（初始化）
  | 'UserPromptSubmit'  // 用户输入前（预处理）

type Hook = {
  type: 'command' | 'prompt' | 'callback'
  command?: string      // 执行shell命令
  prompt?: string       // 注入prompt
  callback?: Function   // 程序化处理
}
```

**执行流程**：
```typescript
// PreToolUse hook示例
for await (const hook of executeHooks('PreToolUse')) {
  if (hook.decision === 'block') {
    return createBlockedMessage(hook.reason)
  }
  if (hook.additionalContext) {
    context.push(hook.additionalContext)
  }
}
```

**价值**：
- 责任链模式：多个hook按顺序执行
- 零侵入：核心代码不知hook存在
- 灵活：命令/prompt/回调三种hook类型

## 设计模式

| 模式 | 应用 | 价值 |
|---|---|---|
| 依赖倒置 | Tool抽象 | 核心不依赖具体工具 |
| 策略模式 | Command类型 | 不同命令不同执行策略 |
| 责任链 | Hooks | 多个hook顺序执行 |
| 模板方法 | Skill | 定义工作流骨架 |

## 源码跳转

- @src/Tool.ts:1-150 Tool抽象定义
- @src/commands.ts:1-150 Command注册
- @skills/bundled/simplify.ts:1-70 Skill示例
- @types/hooks.ts:1-291 Hooks完整定义

## 可复用经验

1. **依赖倒置**：核心定义接口，扩展实现接口，核心不依赖扩展
2. **Zod schema**：一份定义，运行时验证 + 编译时类型
3. **函数式配置**：isConcurrencySafe/canUse用函数而非属性，支持动态决策
4. **Hook三层抽象**：command/prompt/callback，覆盖不同扩展场景
5. **Skill组合Tool**：高层抽象组合低层能力，避免重复