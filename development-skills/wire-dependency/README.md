# Wire依赖注入

## Wire核心原理

Wire是Google推出的**编译期依赖注入工具**，通过代码生成自动组装依赖关系，避免运行时反射带来的性能损耗和错误。

## Wire工作流程

```
┌──────────────────────────────────────┐
│ 1. 各层声明ProviderSet                │
│    data.ProviderSet: NewUserRepo      │
│    biz.ProviderSet: NewUserUsecase    │
│    service.ProviderSet: UserService   │
└──────────────────────────────────────┘
                ↓
┌──────────────────────────────────────┐
│ 2. wire.go声明依赖注入入口            │
│    wireApp(...params) -> (App, error) │
└──────────────────────────────────────┘
                ↓
┌──────────────────────────────────────┐
│ 3. make generate（执行wire命令）      │
│    wire gen cmd/server                │
└──────────────────────────────────────┘
                ↓
┌──────────────────────────────────────┐
│ 4. wire_gen.go自动生成                │
│    完整依赖注入代码（禁止手动修改）    │
└──────────────────────────────────────┘
                ↓
┌──────────────────────────────────────┐
│ 5. main.go调用wireApp                 │
│    app, cleanup, err := wireApp(...)  │
└──────────────────────────────────────┘
```

## 各层ProviderSet声明

### Data层ProviderSet

**文件**：@data.go:24-75

```go
var ProviderSet = wire.NewSet(
    NewData,              // 基础设施：DB、Redis、OSS
    NewTransaction,       // 事务管理器（biz.Transaction接口）
    NewUserRepo,          // 实现 biz.UserRepo
    NewUserAuthRepo,      // 实现 biz.UserAuthRepo
    NewAgentRepo,         // 实现 biz.AgentRepo
    NewModelRepo,         // 实现 biz.ModelRepo
    NewFileRepo,          // 实现 biz.FileRepo
    NewStorageRepo,       // 实现 biz.StorageRepo
    NewRedisStore,        // Redis客户端
    NewSmsSender,         // 短信发送器
    NewWeChatClient,      // 微信客户端
    NewSendCloudClient,   // 邮件发送客户端
    NewDatacenterClient,  // 数据中心SDK
    NewURLSigner,         // 文件URL签名器
)
```

**关键要点**：
- **NewData必须声明**：提供基础设施容器
- **每个Repo对应一个Provider**：返回Biz层接口类型
- **第三方SDK也需声明**：如短信、邮件、OAuth客户端

### Biz层ProviderSet

**文件**：`internal/biz/biz.go`

```go
var ProviderSet = wire.NewSet(
    NewUserAuthUsecase,   // 需要注入：UserRepo + UserAuthRepo
    NewUserUsecase,       // 需要注入：UserRepo + UserAuthRepo
    NewAgentUsecase,      // 需要注入：AgentRepo
    NewModelUsecase,      // 需要注入：ModelRepo + FileRepo + StorageRepo
    NewFileUsecase,       // 需要注入：FileRepo + StorageRepo
    NewAgentProjectUsecase, // 需要注入：多个Repo
)
```

**关键要点**：
- **Usecase构造函数声明依赖**：Wire自动查找对应Repo Provider

### Service层ProviderSet

**文件**：`internal/service/service.go`

```go
var ProviderSet = wire.NewSet(
    NewUserAuthService,   // 需要注入：UserAuthUsecase + UserUsecase + UserAuthRepo + SMS/Email/WeChat
    NewUserService,       // 需要注入：UserUsecase
    NewAgentService,      // 需要注入：AgentUsecase
    NewModelChatService,  // 需要注入：ModelUsecase + TaskUsecase
    NewDramaProjectService, // 需要注入：AgentProjectUsecase + FileUsecase
)
```

### Server层ProviderSet

**文件**：`internal/server/server.go`

```go
var ProviderSet = wire.NewSet(
    NewHTTPServer,  // 需要注入：所有Service + 配置
    NewGRPCServer,  // 需要注入：所有Service + 配置
)
```

## Wire入口声明

**文件**：@wire.go:21-23

```go
//go:build wireinject
// +build wireinject

package main

// wireApp声明依赖注入入口（Wire会根据此函数签名生成实现）
func wireApp(*conf.Server, *conf.Trace, *conf.Data, *conf.Third, *conf.OpenClaw, log.Logger) (*kratos.App, func(), error) {
    panic(wire.Build(server.ProviderSet, data.ProviderSet, biz.ProviderSet, service.ProviderSet, newApp))
}
```

**关键要素**：
- **build tag**：`//go:build wireinject`（禁止编译到最终二进制）
- **函数签名**：输入参数（配置、Logger）→ 输出结果（App、cleanup函数）
- **wire.Build**：列出所有ProviderSet + `newApp`（最终组装函数）

## Wire自动生成代码

**文件**：`cmd/server/wire_gen.go`（make generate自动生成）

```go
// wire_gen.go（自动生成，禁止手动修改）
func wireApp(confServer *conf.Server, confTrace *conf.Trace, confData *conf.Data, ...) (*kratos.App, func(), error) {
    // 1. 初始化Data层基础设施
    dataData, cleanup, err := data.NewData(confData)
    if err != nil {
        return nil, nil, err
    }

    // 2. 初始化Data层Repo
    userRepo := data.NewUserRepo(dataData, urlSigner, logger)
    userAuthRepo := data.NewUserAuthRepo(dataData, logger)

    // 3. 初始化Biz层Usecase
    userAuthUsecase := biz.NewUserAuthUsecase(userRepo, userAuthRepo, logger)
    userUsecase := biz.NewUserUsecase(userRepo, userAuthRepo, logger)

    // 4. 初始化Service层
    userAuthService := service.NewUserAuthService(userAuthUsecase, userUsecase, userAuthRepo, smsSender, ...)

    // 5. 初始化HTTP Server
    httpServer := server.NewHTTPServer(confServer, confData, ..., userAuthService, ...)

    // 6. 组装App
    app := newApp(httpServer, grpcServer, logger)
    return app, func() {
        cleanup()
        // ...其他资源释放
    }, nil
}
```

**优势**：
- **编译期检查**：依赖缺失会在编译时报错（而非运行时）
- **性能无损**：纯Go代码生成（无反射开销）
- **可视化依赖**：可直接阅读生成的代码理解依赖关系

## 新增模块时Wire操作步骤

### 1. 新增Repo（Data层）

```go
// internal/data/drama_asset.go
func NewDramaAssetRepo(data *Data, signer *URLSigner, logger log.Logger) biz.DramaAssetRepo {
    return &dramaAssetRepo{data: data, signer: signer, log: log.NewHelper(logger)}
}
```

**更新ProviderSet**：
```go
// internal/data/data.go
var ProviderSet = wire.NewSet(
    // ...已有Provider
    NewDramaAssetRepo,  // ← 新增
)
```

### 2. 新增Usecase（Biz层）

```go
// internal/biz/drama_asset.go
func NewDramaAssetUsecase(repo DramaAssetRepo, fileRepo FileRepo, storage StorageRepo, logger log.Logger) *DramaAssetUsecase {
    return &DramaAssetUsecase{repo: repo, fileRepo: fileRepo, storage: storage, log: log.NewHelper(logger)}
}
```

**更新ProviderSet**：
```go
// internal/biz/biz.go
var ProviderSet = wire.NewSet(
    // ...已有Provider
    NewDramaAssetUsecase,  // ← 新增
)
```

### 3. 新增Service（Service层）

```go
// internal/service/drama_asset.go
func NewDramaAssetService(uc *biz.DramaAssetUsecase, fileUc *biz.FileUsecase, logger log.Logger) *DramaAssetService {
    return &DramaAssetService{uc: uc, fileUc: fileUc, log: log.NewHelper(logger)}
}
```

**更新ProviderSet**：
```go
// internal/service/service.go
var ProviderSet = wire.NewSet(
    // ...已有Provider
    NewDramaAssetService,  // ← 新增
)
```

### 4. 更新HTTP Server依赖注入

```go
// internal/server/http.go
func NewHTTPServer(..., dramaAsset *service.DramaAssetService, ...) *http.Server {
    // 注册路由
    dramav1.RegisterDramaAssetHTTPServer(srv, dramaAsset)
}
```

### 5. 生成Wire代码

```bash
make generate  # 等价于 wire gen cmd/server + go mod tidy
```

## Wire常见错误

### 错误1：Provider未声明

**症状**：`wire: no provider found for biz.UserRepo`

**原因**：Data层未在ProviderSet中声明 `NewUserRepo`

**解决**：在 `data/data.go` 的 ProviderSet 添加 `NewUserRepo`

### 错误2：循环依赖

**症状**：`wire: cycle detected: A -> B -> A`

**原因**：Usecase A依赖Repo B，Repo B依赖Usecase A

**解决**：重构依赖关系，抽取公共逻辑到独立模块

### 错误3：类型不匹配

**症状**：`wire: type mismatch: expected biz.UserRepo, got *data.userRepo`

**原因**：NewUserRepo返回值类型错误（返回具体类型而非接口）

**解决**：构造函数返回Biz层接口类型：

```go
// 正确
func NewUserRepo(...) biz.UserRepo {
    return &userRepo{...}
}

// 错误
func NewUserRepo(...) *userRepo {  // ← 应返回接口
    return &userRepo{...}
}
```

## Wire调试技巧

### 1. 查看依赖关系图

```bash
wire show cmd/server
```

输出依赖关系树（可视化依赖链）

### 2. 查看生成的代码

直接阅读 `wire_gen.go`，理解依赖组装顺序

### 3. 添加新Provider后立即生成

每添加一个Provider，立即运行 `make generate` 检查依赖完整性

---

**延伸阅读**：
- [user-management/README.md](../user-management/README.md) - 完整四层实现示例