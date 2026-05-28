# Kratos 微服务架构总览

## 核心架构理念

本项目采用 **Go Kratos v2** 微服务框架，严格遵循 **四层分层架构** + **依赖倒置原则（DIP）**，实现业务逻辑与基础设施解耦。

```
┌─────────────────────────────────────────────────┐
│ Service Layer（服务层）                           │ ← Proto生成的HTTP/gRPC接口
│ - 参数校验、响应组装                              │
│ - 调用 Biz 层业务用例                             │
└─────────────────────────────────────────────────┘
                       ↓
┌─────────────────────────────────────────────────┐
│ Biz Layer（业务逻辑层）                           │ ← 领域模型 + Repo接口定义
│ - 纯业务逻辑（Usecase）                           │
│ - 不依赖具体数据实现                              │
│ - 定义 Repo 接口（仓储模式）                      │
└─────────────────────────────────────────────────┘
                       ↓
┌─────────────────────────────────────────────────┐
│ Data Layer（数据访问层）                          │ ← Repo接口实现 + GORM数据模型
│ - 实现 Biz 层定义的 Repo 接口                    │
│ - 数据库操作 + 模型转换                           │
│ - 外部服务调用                                   │
└─────────────────────────────────────────────────┘
                       ↓
┌─────────────────────────────────────────────────┐
│ Infrastructure（基础设施）                       │
│ - MySQL（GORM）+ Redis + OSS/S3                 │
└─────────────────────────────────────────────────┘
```

## 关键设计原则

### 1. 依赖倒置（DIP）
- **Biz 层定义接口**（`UserRepo interface`），Data 层实现
- 业务逻辑不依赖数据库实现细节
- 可轻松切换数据库（MySQL → PostgreSQL）而不影响业务层

### 2. Context 全链路传递
- HTTP Request → Service → Biz → Data → GORM `.WithContext(ctx)`
- 支持链路追踪、事务传播、超时控制
- 禁止在中间层丢失 Context

### 3. Wire 自动依赖注入
- 各层通过 `ProviderSet` 声明依赖
- `wire.go` → `wire_gen.go`（自动生成）
- 编译期依赖检查，避免运行时错误

### 4. Proto First（API 定义优先）
- 所有接口先定义 `.proto` → `make api` 生成代码
- Service 层实现骨架由 `kratos proto server` 生成
- 响应格式标准化：成功=HTTP 200+Data，失败=Kratos Error

### 5. 中间件分层管控
- **全局中间件**：Recovery、Tracing、Validate
- **选择性中间件**：JWT（公开路由白名单）、RateLimit（按路由匹配）
- **自定义路由中间件**：JWTFilter（SSE流式接口）

## 模块组织结构

```
api/                    # Proto API 定义（按领域/版本）
├── auth/v1/           # 认证服务
├── user/v1/           # 用户服务（user_auth.proto, user_user.proto）
├── agent/v1/          # 智能体服务
├── drama/v1/          # 剧本大模块
│   ├── drama_project.proto    # 项目子模块
│   ├── drama_asset.proto      # 资产子模块
│   └── drama_storyboard.proto # 分镜子模块
└── model/v1/          # AI模型服务

internal/
├── biz/               # 业务逻辑层
│   ├── user.go        # User领域模型 + UserRepo接口 + UserUsecase
│   ├── agent.go       # Agent领域模型 + AgentRepo接口 + AgentUsecase
│   └── drama_project.go # Project领域模型 + Repo接口 + Usecase
├── data/              # 数据访问层
│   ├── user.go        # userRepo结构体（实现biz.UserRepo）+ UserModel（GORM）
│   ├── agent.go       # agentRepo实现 + AgentModel
│   └── drama_project.go # projectRepo实现 + ProjectModel
├── service/           # 服务层
│   ├── user_auth.go   # 实现UserAuthServer（proto生成接口）
│   ├── agent.go       # 实现AgentServer
│   └── drama_project.go # 实现ProjectServer
├── server/            # HTTP/gRPC 服务器初始化
│   ├── http.go        # NewHTTPServer（中间件注册 + 路由绑定）
│   └── middleware.go  # 自定义中间件（JWT黑名单、限流）
├── pkg/               # 内部工具包
│   ├── jwt.go         # JWT生成/解析
│   └── auth_context.go # Context中提取UserID
└── conf/              # 配置定义（proto生成）

cmd/server/
├── main.go            # 程序入口
├── wire.go            # Wire依赖注入声明
└── wire_gen.go        # Wire自动生成（禁止手动修改）
```

## 核心流程示例

**用户登录流程：**
```
1. HTTP POST /user/auth/login → UserAuthService.LoginByPhone()
2. Service层：参数校验 → 调用 UserAuthUsecase.FindByPhone()
3. Biz层：调用 UserRepo.FindByPhone() 接口
4. Data层：userRepo实现 → GORM查询 → toBizUser() 转换模型
5. Service层：生成JWT → 返回 LoginReply（AccessToken + RefreshToken）
```

**项目创建流程（跨Repo协作）：**
```
1. Service: DramaProjectService.CreateProject()
2. Biz: AgentProjectUsecase.CreateProject()
   - 校验归属：CheckProjectOwner()
   - 调用多个Repo：projectRepo.Create() + assetRepo.Create()
3. Data: 各Repo实现并发执行数据库操作
```

## 关键技术栈

| 层级 | 技术选型 | 用途 |
|-----|---------|-----|
| Service | Kratos HTTP/gRPC | Proto生成接口实现 |
| Biz | 纯 Go | 领域模型 + 业务用例 |
| Data | GORM + Redis + OSS | Repo实现 + 数据模型 |
| DI | Google Wire | 编译期依赖注入 |
| API | Protocol Buffers 3 | 接口定义 + 自动生成 |
| Trace | OpenTelemetry | 链路追踪（GORM/Redis） |
| Auth | Kratos JWT Middleware | Bearer Token鉴权 |

## 代码跳转示例

- **四层架构实现**：@http.go → @user_auth.go（Service）→ @user.go（Biz）→ @user.go（Data）
- **Wire依赖注入**：@wire.go → @data.go（ProviderSet）
- **Context传递**：@user.go（Biz）→ @user.go（Data: `db.WithContext(ctx)`）

## 架构优势

1. **可测试性**：Biz层可Mock Repo接口，无需启动数据库
2. **可维护性**：业务逻辑集中在Biz层，不受数据库变化影响
3. **可扩展性**：新增业务模块只需：Proto → Service → Biz → Data → Wire Provider
4. **团队协作**：前后端通过Proto契约并行开发，编译期依赖检查避免集成错误

---

**延伸阅读**：
- [authentication/README.md](../authentication/README.md) - JWT认证与中间件体系
- [wire-dependency/README.md](../wire-dependency/README.md) - Wire依赖注入实战
- [business-module/README.md](../business-module/README.md) - 新模块开发标准流程