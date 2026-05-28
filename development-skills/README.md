# 企业级项目开发工程思路 - Skills体系

## 项目背景

本Skill体系基于 **AI创作应用平台** 项目提炼，完整展示了 **Go Kratos v2 微服务框架** 的企业级开发实践。

**技术栈**：
- **后端框架**：Go Kratos v2
- **数据库**：MySQL + GORM
- **缓存**：Redis
- **对象存储**：阿里云OSS/S3
- **API定义**：Protocol Buffers 3
- **依赖注入**：Google Wire
- **链路追踪**：OpenTelemetry
- **前端**：Vue 3 + Vite

## Skills模块索引

### 1. [Architecture（架构总览）](architecture/README.md)

**核心内容**：
- Kratos四层架构详解（Service → Biz → Data → Infrastructure）
- 依赖倒置原则（DIP）
- Context全链路传递
- 模块组织结构

**适合人群**：架构师、新成员onboarding

**代码示例**：
- @http.go - HTTP服务器初始化与中间件注册
- @wire.go - Wire依赖注入声明

---

### 2. [Authentication（认证鉴权体系）](authentication/README.md)

**核心内容**：
- JWT认证机制（Access Token + Refresh Token）
- Token黑名单实时校验
- 用户状态实时检查
- 公开路由白名单
- OAuth第三方登录（微信、数据中心）
- SSE流式接口鉴权（JWTFilter）

**关键设计**：
- 三层防护：JWT签名验证 → Token黑名单 → 用户状态检查
- Context提取UserID：`pkg.UserIDFromContext(ctx)`

**代码示例**：
- @jwt.go - JWT生成/解析
- @middleware.go - Token黑名单中间件、JWTFilter
- @user_auth_service.go - 登录接口实现

---

### 3. [User Management（用户管理模块）](user-management/README.md)

**核心内容**：
- 完整四层架构实现示例
- Proto API定义 → Service层 → Biz层 → Data层
- Wire依赖注入完整流程
- GORM数据模型 + 模型转换
- Redis验证码存储与校验

**最佳学习路径**：理解四层架构的最佳起点

**代码示例**：
- @user_biz.go - 领域模型 + Repo接口定义 + 业务用例
- @user_data.go - Repo实现 + GORM模型 + 模型转换
- @user_auth_data.go - Redis验证码、Token黑名单

---

### 4. [Database Layer（数据访问层）](database-layer/README.md)

**核心内容**：
- Data层基础设施（DB、Redis、OSS）
- 事务管理（InTx + Context传播）
- 连接池配置（防连接饥饿）
- 敏感字段AES加解密
- OpenTelemetry链路追踪
- GORM查询操作（分页、批量查询、悲观锁）
- Redis缓存规范（键命名、频率限制）
- OSS预签名URL生成

**关键设计**：
- 事务通过Context传播：`d.DB(ctx)` 自动获取事务连接
- 模型转换完整：Data层负责URL签名、字段解密

**代码示例**：
- @data.go - Data层基础设施容器
- @storage.go - OSS文件存储操作

---

### 5. [API Design（Proto API设计规范）](api-design/README.md)

**核心内容**：
- Proto文件组织结构（大模块/子模块）
- Package与Go Package命名规范
- Request/Reply Message设计规范
- 字段注释强制规范（protoc-gen-openapi提取）
- HTTP路由风格（RESTful）
- Kratos CLI开发流程

**核心原则**：
- **Proto First**：所有功能先定义Proto API
- **Response禁止包含code/msg字段**：HTTP 200即成功

**代码示例**：
- @agent.proto - 独立模块Proto示例
- @drama_project.proto - 大模块子模块Proto示例

---

### 6. [Middleware System（中间件系统）](middleware-system/README.md)

**核心内容**：
- Kratos中间件洋葱模型
- 选择性中间件（selector.Server）
- 自定义中间件开发
  - Token黑名单中间件
  - 验证码频率限制中间件
  - 数据中心OAuth鉴权中间件
- 自定义路由中间件（JWTFilter）
- 客户端IP提取

**关键机制**：
- 从Kratos transport提取请求头（不依赖HTTP Request对象）
- 返回Kratos Error（自动映射HTTP状态码）

**代码示例**：
- @middleware.go - 完整中间件实现

---

### 7. [Wire Dependency（Wire依赖注入）](wire-dependency/README.md)

**核心内容**：
- Wire工作流程
- 各层ProviderSet声明
- Wire入口声明（wire.go）
- Wire自动生成代码（wire_gen.go）
- 新增模块时Wire操作步骤
- Wire常见错误与调试技巧

**关键优势**：
- 编译期依赖检查
- 性能无损（纯Go代码生成，无反射）
- 可视化依赖关系

**代码示例**：
- @wire.go - Wire依赖注入声明

---

### 8. [Business Module（业务模块开发实战）](business-module/README.md)

**核心内容**：
- 新增模块标准流程（从Proto到实现）
- 完整示例：Drama Asset模块
  - Proto API定义
  - Biz层（领域模型 + Repo接口 + Usecase）
  - Data层（Repo实现 + GORM模型 + 模型转换）
  - Service层（注入Biz层依赖）
  - Wire依赖注册
  - HTTP路由注册

**关键设计原则**：
- Proto First
- 依赖倒置
- Context传递
- 模型转换完整
- 归属校验集中

**代码示例**：
- @drama_asset.proto - Proto API定义
- @drama_asset_biz.go - Biz层实现
- @drama_asset_data.go - Data层实现
- @drama_asset_service.go - Service层实现

---

## 学习路径推荐

### 路径1：架构理解（全局视角）
1. [Architecture（架构总览）](architecture/README.md)
2. [Wire Dependency（Wire依赖注入）](wire-dependency/README.md)
3. [API Design（Proto API设计规范）](api-design/README.md)

### 路径2：模块开发（实战视角）
1. [User Management（用户管理模块）](user-management/README.md) - 完整四层实现示例
2. [Business Module（业务模块开发实战）](business-module/README.md) - 新模块开发流程
3. [Database Layer（数据访问层）](database-layer/README.md) - GORM + Redis实战

### 路径3：认证鉴权（安全视角）
1. [Authentication（认证鉴权体系）](authentication/README.md)
2. [Middleware System（中间件系统）](middleware-system/README.md)

---

## 关键设计理念总结

### 1. 依赖倒置原则（DIP）
- Biz层定义Repo接口，Data层实现
- 业务逻辑不依赖数据库实现细节

### 2. Context全链路传递
- HTTP Request → Service → Biz → Data → GORM `.WithContext(ctx)`
- 支持链路追踪、事务传播、超时控制

### 3. Proto First（API定义优先）
- 所有接口先定义 `.proto` → `make api` 生成代码
- Service层实现骨架由 `kratos proto server` 生成

### 4. 响应格式标准化
- 成功：HTTP 200 + Reply（禁止包含code/msg字段）
- 失败：Kratos Error（自动映射HTTP状态码）

### 5. 中间件分层管控
- 全局中间件：Recovery、Tracing、Validate
- 选择性中间件：JWT（公开路由白名单）、RateLimit（按路由匹配）
- 自定义路由中间件：JWTFilter（SSE流式接口）

### 6. Wire编译期依赖注入
- 各层通过 `ProviderSet` 声明依赖
- `make generate` 自动生成依赖注入代码
- 编译期依赖检查，避免运行时错误

---

## 快速查阅指南

| 需求 | 推荐模块 |
|-----|---------|
| 理解四层架构 | [Architecture](architecture/README.md) |
| 实现用户登录 | [Authentication](authentication/README.md) + [User Management](user-management/README.md) |
| 新增业务模块 | [Business Module](business-module/README.md) + [API Design](api-design/README.md) |
| 数据库操作 | [Database Layer](database-layer/README.md) |
| 自定义中间件 | [Middleware System](middleware-system/README.md) |
| Wire依赖注入 | [Wire Dependency](wire-dependency/README.md) |

---

## 项目文档索引

- **项目开发指南**：`/CLAUDE.md` - 完整开发规范与流程
- **API文档**：`api/` - Proto API定义（OpenAPI文档生成）
- **配置模板**：`configs/config.example.yaml` - 运行时配置

---

## 贡献与维护

本Skill体系由 **AI创作应用平台** 项目提炼，持续演进中。如有改进建议或新增模块需求，请在项目中提Issue或PR。

**维护原则**：
1. 保持文档简洁（每个README ≤ 300行）
2. 代码示例从源码提取（避免过时）
3. 新增模块遵循现有结构

---

**Happy Coding! 🚀**