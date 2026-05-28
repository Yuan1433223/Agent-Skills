# 业务模块开发实战（完整流程）

## 新增模块标准流程（从Proto到实现）

以 **Drama Asset（剧本资产）模块** 为例，展示完整开发步骤。

### 第1步：创建Proto API定义

```bash
# 使用Kratos CLI创建Proto骨架
kratos proto add api/drama/v1/drama_asset.proto
```

生成的骨架文件：
```protobuf
syntax = "proto3";
package api.drama.v1;
option go_package = "github.com/go-kratos/kratos-layout/api/drama/v1;v1";

import "google/api/annotations.proto";

service Asset {
  rpc CreateAsset (CreateAssetRequest) returns (CreateAssetReply);
  rpc UpdateAsset (UpdateAssetRequest) returns (UpdateAssetReply);
  rpc DeleteAsset (DeleteAssetRequest) returns (DeleteAssetReply);
  rpc GetAsset (GetAssetRequest) returns (GetAssetReply);
  rpc ListAsset (ListAssetRequest) returns (ListAssetReply);
}

// 空实现（需手动补充）
message CreateAssetRequest {}
message CreateAssetReply {}
```

**手动编辑Proto**：补充字段注释、HTTP路由注解

```protobuf
// 完整Proto定义（见 @drama_asset.proto）
service Asset {
  // 创建资产
  rpc CreateAsset (CreateAssetRequest) returns (CreateAssetReply) {
    option (google.api.http) = {
      post: "/drama/asset"
      body: "*"
    };
  };

  // 获取资产详情
  rpc GetAsset (GetAssetRequest) returns (GetAssetReply) {
    option (google.api.http) = {
      get: "/drama/asset/{id}"
    };
  };
}

// 创建资产请求
message CreateAssetRequest {
  // 项目ID，必填
  int64 project_id = 1;
  // 资产类型，必填，枚举值: 1-角色 2-场景 3-道具
  int32 asset_type = 2;
  // 资产名称，必填
  string name = 3;
  // 资产描述，选填
  string description = 4;
  // 参考图文件ID，选填，0表示无参考图
  int64 reference_file_id = 5;
}

// 创建资产响应（禁止包含code/msg字段）
message CreateAssetReply {
  // 创建结果数据
  CreateAssetData data = 1;
}

message CreateAssetData {
  // 资产ID
  int64 id = 1;
  // 资产名称
  string name = 2;
}
```

### 第2步：生成Go客户端代码

```bash
# 生成单个Proto的Go代码
kratos proto client api/drama/v1/drama_asset.proto

# 或批量生成所有Proto
make api
```

生成的文件（在同目录下）：
- `drama_asset.pb.go`：Message定义
- `drama_asset_http.pb.go`：HTTP Server接口 + 客户端
- `drama_asset_grpc.pb.go`：gRPC Server接口 + 客户端

### 第3步：生成Service层骨架

```bash
kratos proto server api/drama/v1/drama_asset.proto -t internal/service
```

生成的Service骨架：
```go
// internal/service/drama_asset.go
type AssetService struct {
    v1.UnimplementedAssetServer
}

func NewAssetService() *AssetService {
    return &AssetService{}
}

func (s *AssetService) CreateAsset(ctx context.Context, req *v1.CreateAssetRequest) (*v1.CreateAssetReply, error) {
    return &v1.CreateAssetReply{}, nil  // 空实现
}
// ...其他RPC方法空实现
```

### 第4步：实现Biz层（领域模型 + Repo接口 + Usecase）

**文件**：`internal/biz/drama_asset.go`

```go
package biz

import (
    "context"
    kratosErrors "github.com/go-kratos/kratos/v2/errors"
    "github.com/go-kratos/kratos/v2/log"
)

// 领域模型（纯业务对象，不含ORM标签）
type DramaAsset struct {
    ID               int64
    ProjectID        int64
    AssetType        int8    // 1角色 2场景 3道具
    Name             string
    Description      string
    ReferencePrompt  string  // AI生成的绘画提示词
    ReferenceFileID  *int64  // 参考图文件ID
    GenerationStatus int8    // 1待生成 2生成中 3完成 4失败
    CreatedAt        time.Time
    UpdatedAt        time.Time
}

// Repo接口定义（依赖倒置）
type DramaAssetRepo interface {
    Create(ctx context.Context, asset *DramaAsset) (*DramaAsset, error)
    Update(ctx context.Context, asset *DramaAsset) error
    Delete(ctx context.Context, id int64, projectID int64) error
    FindByID(ctx context.Context, id int64) (*DramaAsset, error)
    ListByProject(ctx context.Context, projectID int64, assetType int8) ([]*DramaAsset, error)
    CountByProject(ctx context.Context, projectID int64) (int32, error)
    DeleteByProject(ctx context.Context, projectID int64) error  // 级联删除
}

// 业务用例
type DramaAssetUsecase struct {
    repo      DramaAssetRepo
    projectRepo AgentProjectRepo  // 跨Repo协作
    fileRepo    FileRepo
    storage     StorageRepo
    log         *log.Helper
}

func NewDramaAssetUsecase(repo DramaAssetRepo, projectRepo AgentProjectRepo, fileRepo FileRepo, storage StorageRepo, logger log.Logger) *DramaAssetUsecase {
    return &DramaAssetUsecase{repo: repo, projectRepo: projectRepo, fileRepo: fileRepo, storage: storage, log: log.NewHelper(logger)}
}

// 创建资产（校验项目归属）
func (uc *DramaAssetUsecase) CreateAsset(ctx context.Context, asset *DramaAsset, userID int64) (*DramaAsset, error) {
    // 1. 校验项目归属
    if _, err := uc.projectRepo.CheckProjectOwner(ctx, asset.ProjectID, userID); err != nil {
        return nil, err
    }

    // 2. 设置默认状态
    if asset.GenerationStatus == 0 {
        asset.GenerationStatus = 1  // 待生成
    }

    // 3. 创建资产
    return uc.repo.Create(ctx, asset)
}

// 删除资产（校验归属）
func (uc *DramaAssetUsecase) DeleteAsset(ctx context.Context, id int64, projectID int64, userID int64) error {
    // 1. 校验项目归属
    if _, err := uc.projectRepo.CheckProjectOwner(ctx, projectID, userID); err != nil {
        return nil, err
    }

    // 2. 删除资产
    return uc.repo.Delete(ctx, id, projectID)
}

// 获取资产详情（附带参考图URL）
func (uc *DramaAssetUsecase) GetAsset(ctx context.Context, id int64) (*DramaAsset, error) {
    asset, err := uc.repo.FindByID(ctx, id)
    if err != nil {
        return nil, kratosErrors.NotFound("NOT_FOUND", "资产不存在")
    }

    // 补充参考图URL（Data层只存储FileID，Biz层不处理URL签名）
    // Service层调用 fileUc.PresignedURL() 获取签名URL

    return asset, nil
}

// 项目资产列表（按类型筛选）
func (uc *DramaAssetUsecase) ListAssets(ctx context.Context, projectID int64, assetType int8, userID int64) ([]*DramaAsset, error) {
    // 1. 校验项目归属
    if _, err := uc.projectRepo.CheckProjectOwner(ctx, projectID, userID); err != nil {
        return nil, err
    }

    // 2. 查询资产列表
    return uc.repo.ListByProject(ctx, projectID, assetType)
}
```

**Biz层设计要点**：
- **领域模型不含ORM标签**（与数据库解耦）
- **Repo接口定义完整**（包含级联删除、统计等方法）
- **跨Repo协作**（Usecase可注入多个Repo）
- **校验归属逻辑集中在Usecase**（Service层只做编排）

### 第5步：实现Data层（Repo实现 + GORM模型 + 模型转换）

**文件**：`internal/data/drama_asset.go`

```go
package data

import (
    "context"
    "github.com/go-kratos/kratos-layout/internal/biz"
    "github.com/go-kratos/kratos-layout/internal/data/models"
    "github.com/go-kratos/kratos/v2/log"
    "gorm.io/gorm"
)

// GORM数据模型（含ORM标签）
type DramaAssetModel struct {
    ID               int64          `gorm:"primaryKey;autoIncrement"`
    ProjectID        int64          `gorm:"index;not null"`  // 外键关联
    AssetType        int8           `gorm:"type:tinyint;index"`
    Name             string         `gorm:"type:varchar(100);index"`
    Description      string         `gorm:"type:varchar(500)"`
    ReferencePrompt  string         `gorm:"type:text"`
    ReferenceFileID  *int64         `gorm:"index"`
    GenerationStatus int8           `gorm:"type:tinyint;default:1"`
    CreatedAt        time.Time
    UpdatedAt        time.Time
    DeletedAt        gorm.DeletedAt `gorm:"index"`  // 软删除
}

func (DramaAssetModel) TableName() string { return "drama_assets" }

// Repo实现（小写未导出结构体）
type dramaAssetRepo struct {
    data   *Data
    signer *URLSigner
    log    *log.Helper
}

// 构造函数（返回Biz层接口类型）
func NewDramaAssetRepo(data *Data, signer *URLSigner, logger log.Logger) biz.DramaAssetRepo {
    return &dramaAssetRepo{data: data, signer: signer, log: log.NewHelper(logger)}
}

// 创建资产
func (r *dramaAssetRepo) Create(ctx context.Context, asset *biz.DramaAsset) (*biz.DramaAsset, error) {
    m := &DramaAssetModel{
        ProjectID:        asset.ProjectID,
        AssetType:        asset.AssetType,
        Name:             asset.Name,
        Description:      asset.Description,
        ReferencePrompt:  asset.ReferencePrompt,
        ReferenceFileID:  asset.ReferenceFileID,
        GenerationStatus: asset.GenerationStatus,
    }
    if err := r.data.db.WithContext(ctx).Create(m).Error; err != nil {
        return nil, err
    }
    return r.toBizAsset(m), nil
}

// 删除资产（软删除）
func (r *dramaAssetRepo) Delete(ctx context.Context, id int64, projectID int64) error {
    return r.data.db.WithContext(ctx).
        Where("id = ? AND project_id = ?", id, projectID).
        Delete(&DramaAssetModel{}).Error
}

// 级联删除（删除项目时删除所有资产）
func (r *dramaAssetRepo) DeleteByProject(ctx context.Context, projectID int64) error {
    return r.data.db.WithContext(ctx).
        Where("project_id = ?", projectID).
        Delete(&DramaAssetModel{}).Error
}

// 查询资产详情
func (r *dramaAssetRepo) FindByID(ctx context.Context, id int64) (*biz.DramaAsset, error) {
    var m DramaAssetModel
    if err := r.data.db.WithContext(ctx).First(&m, id).Error; err != nil {
        return nil, err
    }
    return r.toBizAsset(&m), nil
}

// 项目资产列表
func (r *dramaAssetRepo) ListByProject(ctx context.Context, projectID int64, assetType int8) ([]*biz.DramaAsset, error) {
    var records []DramaAssetModel
    query := r.data.db.WithContext(ctx).Where("project_id = ?", projectID)
    if assetType > 0 {
        query = query.Where("asset_type = ?", assetType)
    }
    if err := query.Order("created_at DESC").Find(&records).Error; err != nil {
        return nil, err
    }

    // 批量转换
    assets := make([]*biz.DramaAsset, 0, len(records))
    for _, rec := range records {
        assets = append(assets, r.toBizAsset(&rec))
    }
    return assets, nil
}

// 模型转换：Data模型 → Biz领域模型
func (r *dramaAssetRepo) toBizAsset(m *DramaAssetModel) *biz.DramaAsset {
    return &biz.DramaAsset{
        ID:               m.ID,
        ProjectID:        m.ProjectID,
        AssetType:        m.AssetType,
        Name:             m.Name,
        Description:      m.Description,
        ReferencePrompt:  m.ReferencePrompt,
        ReferenceFileID:  m.ReferenceFileID,
        GenerationStatus: m.GenerationStatus,
        CreatedAt:        m.CreatedAt,
        UpdatedAt:        m.UpdatedAt,
    }
}
```

**Data层设计要点**：
- **GORM模型含完整ORM标签**（索引、外键、软删除）
- **Repo实现返回Biz层接口类型**（依赖倒置）
- **Context必须传递**：`.WithContext(ctx)`
- **批量转换避免N+1问题**：一次查询多记录

### 第6步：完善Service层（注入Biz层依赖）

**文件**：`internal/service/drama_asset.go`

```go
package service

import (
    "context"
    v1 "github.com/go-kratos/kratos-layout/api/drama/v1"
    "github.com/go-kratos/kratos-layout/internal/biz"
    "github.com/go-kratos/kratos-layout/internal/pkg"
    "github.com/go-kratos/kratos/v2/log"
)

type AssetService struct {
    v1.UnimplementedAssetServer
    uc     *biz.DramaAssetUsecase
    fileUc *biz.FileUsecase
    log    *log.Helper
}

func NewAssetService(uc *biz.DramaAssetUsecase, fileUc *biz.FileUsecase, logger log.Logger) *AssetService {
    return &AssetService{uc: uc, fileUc: fileUc, log: log.NewHelper(logger)}
}

// 创建资产
func (s *AssetService) CreateAsset(ctx context.Context, req *v1.CreateAssetRequest) (*v1.CreateAssetReply, error) {
    userID, ok := pkg.UserIDFromContext(ctx)
    if !ok {
        return nil, kratosErrors.Unauthorized("UNAUTHORIZED", "未登录")
    }

    asset, err := s.uc.CreateAsset(ctx, &biz.DramaAsset{
        ProjectID:       req.ProjectId,
        AssetType:       int8(req.AssetType),
        Name:            req.Name,
        Description:     req.Description,
        ReferenceFileID: &req.ReferenceFileId,
    }, userID)
    if err != nil {
        return nil, err
    }

    return &v1.CreateAssetReply{
        Data: &v1.CreateAssetData{
            Id:   asset.ID,
            Name: asset.Name,
        },
    }, nil
}

// 获取资产详情
func (s *AssetService) GetAsset(ctx context.Context, req *v1.GetAssetRequest) (*v1.GetAssetReply, error) {
    userID, ok := pkg.UserIDFromContext(ctx)
    if !ok {
        return nil, kratosErrors.Unauthorized("UNAUTHORIZED", "未登录")
    }

    asset, err := s.uc.GetAsset(ctx, req.Id)
    if err != nil {
        return nil, err
    }

    // 补充参考图URL（Service层调用fileUc）
    var referenceURL string
    if asset.ReferenceFileID != nil && *asset.ReferenceFileID > 0 {
        referenceURL = s.fileUc.PresignedURL(ctx, *asset.ReferenceFileID)
    }

    return &v1.GetAssetReply{
        Data: &v1.AssetData{
            Id:               asset.ID,
            ProjectId:        asset.ProjectID,
            AssetType:        int32(asset.AssetType),
            Name:             asset.Name,
            Description:      asset.Description,
            ReferencePrompt:  asset.ReferencePrompt,
            ReferenceFileId:  *asset.ReferenceFileID,
            ReferenceUrl:     referenceURL,
            GenerationStatus: int32(asset.GenerationStatus),
        },
    }, nil
}
```

**Service层设计要点**：
- **注入Biz层Usecase**（不直接依赖Repo）
- **Context提取UserID**（鉴权后必做）
- **补充URL签名**（调用fileUc，不在Biz层处理）
- **返回Proto Reply**（禁止包含code/msg字段）

### 第7步：注册Wire依赖

**各层ProviderSet添加新Provider**：

```go
// internal/data/data.go
var ProviderSet = wire.NewSet(
    // ...已有Provider
    NewDramaAssetRepo,  // ← 新增
)

// internal/biz/biz.go
var ProviderSet = wire.NewSet(
    // ...已有Provider
    NewDramaAssetUsecase,  // ← 新增
)

// internal/service/service.go
var ProviderSet = wire.NewSet(
    // ...已有Provider
    NewAssetService,  // ← 新增
)
```

### 第8步：注册HTTP路由

**文件**：`internal/server/http.go`

```go
func NewHTTPServer(..., dramaAsset *service.AssetService, ...) *http.Server {
    srv := http.NewServer(...)

    // 注册Proto生成的HTTP路由
    dramav1.RegisterDramaAssetHTTPServer(srv, dramaAsset)

    return srv
}
```

**如需公开访问**（不鉴权），添加到白名单：
```go
var publicOperations = map[string]struct{}{
    // ...已有公开路由
    dramav1.OperationAssetListAssets: {},  // ← 新增公开接口
}
```

### 第9步：数据库迁移

**开发环境**：添加到AutoMigrate（仅开发环境使用）

```go
// internal/data/data.go
db.AutoMigrate(
    // ...已有模型
    &DramaAssetModel{},  // ← 新增
)
```

**生产环境**：使用数据库迁移工具（如 `golang-migrate/migrate`）

### 第10步：生成Wire代码

```bash
make generate  # wire gen cmd/server + go mod tidy
```

Wire自动生成 `cmd/server/wire_gen.go`（依赖注入完整实现）。

### 第11步：编译与运行

```bash
make build  # 编译到 ./bin/
./bin/server -conf ./configs/config.yaml
```

## 完整开发流程总结

| 步骤 | 命令 | 生成文件 |
|-----|-----|---------|
| 1. 创建Proto骨架 | `kratos proto add api/drama/v1/drama_asset.proto` | Proto骨架 |
| 2. 补充Proto定义 | 手动编辑 | 完整Proto（含注释+HTTP路由） |
| 3. 生成Go代码 | `kratos proto client api/drama/v1/drama_asset.proto` | pb.go / http.pb.go / grpc.pb.go |
| 4. 生成Service骨架 | `kratos proto server api/drama/v1/drama_asset.proto -t internal/service` | service/drama_asset.go |
| 5. 实现Biz层 | 手动编写 | biz/drama_asset.go |
| 6. 实现Data层 | 手动编写 | data/drama_asset.go |
| 7. 完善Service层 | 手动补充依赖注入 | service/drama_asset.go |
| 8. 注册Wire Provider | 手动编辑 | data/biz/service ProviderSet |
| 9. 注册HTTP路由 | 手动编辑 | server/http.go |
| 10. 数据库迁移 | 手动添加到AutoMigrate | data/data.go |
| 11. 生成Wire代码 | `make generate` | cmd/server/wire_gen.go |

## 关键设计原则

1. **Proto First**：所有功能先定义Proto API
2. **依赖倒置**：Biz层定义Repo接口，Data层实现
3. **Context传递**：Service → Biz → Data → GORM `.WithContext(ctx)`
4. **模型转换完整**：Data层负责URL签名、字段解密
5. **归属校验集中**：Usecase统一校验资源归属
6. **批量查询**：避免N+1问题，一次查询多记录

---

**延伸阅读**：
- [architecture/README.md](../architecture/README.md) - 四层架构总览
- [user-management/README.md](../user-management/README.md) - 完整模块实现示例