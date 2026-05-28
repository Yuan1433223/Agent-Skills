# Proto API 设计规范

## 核心原则：Proto First

**所有功能开发必须先定义Proto API**，禁止直接编写Service实现代码。

## Proto文件组织结构

### 按大模块/子模块组织

本项目采用**大模块（domain）+ 子模块（sub-domain）**的组织方式：

```
api/
├── auth/v1/auth.proto                # auth独立模块
├── user/v1/                          # user大模块
│   ├── user_auth.proto               #   认证子模块
│   ├── user_user.proto               #   用户信息子模块
│   ├── user_work.proto               #   作品子模块
│   └── user_announcement.proto       #   公告子模块
├── agent/v1/agent.proto              # agent独立模块
├── drama/v1/                         # drama大模块
│   ├── drama_project.proto           #   项目子模块
│   ├── drama_asset.proto             #   资产子模块
│   ├── drama_chapter.proto           #   章节子模块
│   ├── drama_storyboard.proto        #   分镜子模块
│   └── drama_storyboard_video.proto  #   分镜视频子模块
│   └── drama_style.proto             #   风格子模块
└── model/v1/                         # model大模块
    ├── model_chat.proto              #   聊天子模块
    ├── model_task.proto              #   任务子模块
    ├── model_role.proto              #   角色子模块
    └── model_multi.proto             #   多模态子模块
```

**命名规范**：
- **独立模块**：`api/{module}/v1/{module}.proto`（如 `auth.proto`）
- **大模块子模块**：`api/{module}/v1/{module}_{sub_module}.proto`（如 `drama_project.proto`）

### Package与Go Package

同一大模块下的所有Proto文件共享相同的package和go_package：

```protobuf
// api/drama/v1/drama_project.proto
package api.drama.v1;
option go_package = "github.com/go-kratos/kratos-layout/api/drama/v1;v1";

// api/drama/v1/drama_asset.proto（同大模块）
package api.drama.v1;
option go_package = "github.com/go-kratos/kratos-layout/api/drama/v1;v1";
```

**命名规则**：
- **Package**：`api.<module>.v1`（大模块含子模块时）或 `<module>.v1`（独立模块时）
- **Go Package**：`github.com/go-kratos/kratos-layout/api/<module>/v1;v1`

## Proto标准结构

### 1. Service定义（RPC方法）

```protobuf
service Project {
  // 创建项目
  rpc CreateProject (CreateProjectRequest) returns (CreateProjectReply) {
    option (google.api.http) = {
      post: "/drama/project"
      body: "*"
    };
  };

  // 获取项目详情
  rpc GetProject (GetProjectRequest) returns (GetProjectReply) {
    option (google.api.http) = {
      get: "/drama/project/{id}"
    };
  };

  // 更新项目
  rpc UpdateProject (UpdateProjectRequest) returns (UpdateProjectReply) {
    option (google.api.http) = {
      put: "/drama/project/{id}"
      body: "*"
    };
  };

  // 删除项目
  rpc DeleteProject (DeleteProjectRequest) returns (DeleteProjectReply) {
    option (google.api.http) = {
      delete: "/drama/project/{id}"
    };
  };

  // 项目列表
  rpc ListProjects (ListProjectsRequest) returns (ListProjectsReply) {
    option (google.api.http) = {
      get: "/drama/project/list"
    };
  };
}
```

**HTTP路由风格**：
- **创建**：`POST /<module>/<entity>`
- **查询详情**：`GET /<module>/<entity>/{id}`
- **更新**：`PUT /<module>/<entity>/{id}`
- **删除**：`DELETE /<module>/<entity>/{id}`
- **列表查询**：`GET /<module>/<entity>/list`

### 2. Request Message（请求参数）

**强制规范**：每个字段必须添加前置注释（protoc-gen-openapi提取为OpenAPI文档）

```protobuf
// 创建项目请求
message CreateProjectRequest {
  // 智能体ID，必填
  int64 agent_id = 1;
  // 风格ID，必填
  int64 style_id = 2;
  // 视频模型ID，必填
  int32 video_model_id = 3;
  // 项目名称，必填
  string name = 4;
  // 封面文件ID，选填，0表示无封面
  int64 cover_file_id = 5;
  // 项目描述，选填
  string description = 6;
  // 屏幕方向，必填，枚举值: 1-横屏 2-竖屏
  int32 screen_direction = 7;
  // 每个分镜生成视频数量，选填，默认1
  int32 video_count_per_storyboard = 8;
  // 通道策略，必填，枚举值: 1-成功率优先 2-速度优先 3-价格优先
  int32 channel_strategy = 9;
}
```

**注释格式要求**：
- **前置注释**（写在字段上方一行）：`// 字段含义，必填/选填，枚举值说明`
- **禁止行尾注释**（不会被protoc-gen-openapi提取）

**字段编号规范**：
- 1-15：频繁使用的字段（单字节编码）
- 16-2047：不常用字段（双字节编码）
- 预留编号：`reserved 10, 11;`（删除字段时标注）

### 3. Reply Message（响应参数）

**核心规范**：**禁止包含code/msg/message字段**，HTTP 200即代表成功

```protobuf
// 正确示例：有返回数据
message CreateProjectReply {
  // 创建结果数据
  CreateProjectData data = 1;
}

message CreateProjectData {
  // 项目ID
  int64 id = 1;
  // 项目名称
  string name = 2;
}

// 正确示例：无返回数据（操作成功）
message DeleteProjectReply {}

// 禁止示例（错误写法）
message CreateProjectReply {
  int32 code = 1;              // ← 禁止
  string msg = 2;              // ← 禁止
  CreateProjectData data = 3;
}
```

### 4. 嵌套Message（数据结构）

**Response中的嵌套结构也必须添加注释**（但可省略"必填/选填"标注）：

```protobuf
// 分镜资产摘要
message StoryboardAsset {
  // 资产ID
  int64 id = 1;
  // 资产类型，枚举值: 1-角色 2-场景 3-道具
  int32 asset_type = 2;
  // 资产名称
  string name = 3;
  // 资产描述
  string description = 4;
  // AI生成的绘画提示词
  string reference_prompt = 5;
  // 参考图文件ID，0表示无参考图
  int64 reference_file_id = 6;
  // 生成状态，枚举值: 1-待生成 2-生成中 3-完成 4-失败
  int32 generation_status = 7;
}
```

## Kratos CLI开发流程

### 1. 创建Proto骨架

```bash
# 创建包含标准CRUD方法的proto骨架文件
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
```

**然后手动补充**：
1. RPC方法的HTTP路由注解
2. Request/Reply Message的字段定义
3. 所有字段的中文注释

### 2. 生成Go客户端代码

```bash
# 生成单个proto的Go代码
kratos proto client api/drama/v1/drama_asset.proto

# 批量生成所有proto（Makefile）
make api
```

生成的文件（在proto同目录下）：
- `drama_asset.pb.go`：Message定义
- `drama_asset_http.pb.go`：HTTP客户端 + Server接口
- `drama_asset_grpc.pb.go`：gRPC客户端 + Server接口

### 3. 生成Service实现骨架

```bash
# 生成Service层骨架到internal/service/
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
    return &v1.CreateAssetReply{}, nil
}

// ...其他RPC方法空实现
```

**注意**：如果文件已存在，不会覆盖，需手动添加新方法。

## Proto字段类型映射

| Proto类型 | Go类型 | 用途 |
|----------|-------|------|
| `int32` / `int64` | `int32` / `int64` | ID、计数器、枚举值 |
| `string` | `string` | 文本、手机号、邮箱 |
| `bool` | `bool` | 开关状态 |
| `float` / `double` | `float32` / `float64` | 价格、评分（推荐用decimal.Decimal） |
| `bytes` | `[]byte` | 二进制数据（文件、图片） |
| `repeated string` | `[]string` | 字符串数组（标签列表） |
| `repeated AssetItem` | `[]*AssetItem` | 对象数组（列表数据） |
| `google.protobuf.Timestamp` | `time.Time` | 时间戳（推荐用int64） |

**时间字段推荐用int64**：
```protobuf
message TaskReply {
  // 创建时间（Unix时间戳，秒）
  int64 created_at = 1;
  // 更新时间（Unix时间戳，秒）
  int64 updated_at = 2;
}
```

## OpenAPI文档生成

```bash
# 安装protoc-gen-openapi插件
go install github.com/google/gnostic/cmd/protoc-gen-openapi@latest

# 生成openapi.yaml
protoc --openapi_out=. --openapi_opt=logtostderr=true api/**/*.proto
```

**生成的OpenAPI文档会提取Proto注释作为参数描述**，因此**必须添加完整注释**。

## Proto设计常见错误

### 错误1：Response包含code/msg字段

```protobuf
// 错误
message LoginReply {
  int32 code = 1;    // ← 禁止
  string msg = 2;    // ← 禁止
  string token = 3;
}

// 正确
message LoginReply {
  string token = 1;
}
```

### 错误2：缺少字段注释

```protobuf
// 错误（OpenAPI文档无参数说明）
message CreateProjectRequest {
  int64 agent_id = 1;
  string name = 2;
}

// 正确
message CreateProjectRequest {
  // 智能体ID，必填
  int64 agent_id = 1;
  // 项目名称，必填
  string name = 2;
}
```

### 错误3：使用行尾注释

```protobuf
// 错误（行尾注释不会被protoc-gen-openapi提取）
message CreateProjectRequest {
  int32 screen_direction = 7;  // 1横屏 2竖屏
}

// 正确（前置注释）
message CreateProjectRequest {
  // 屏幕方向，必填，枚举值: 1-横屏 2-竖屏
  int32 screen_direction = 7;
}
```

## Proto文件示例

完整示例：@agent.proto、@drama_project.proto

---

**延伸阅读**：
- [business-module/README.md](../business-module/README.md) - 从Proto到实现的完整流程