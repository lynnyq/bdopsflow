# BDopsFlow 使用指南

本文档是 BDopsFlow 分布式任务调度平台的综合使用指南，涵盖项目概述、架构设计、快速开始、功能详解、API参考、错误码参考、数据库设计、部署指南、开发指南和安全建议。

## 目录

- [1. 项目概述](#1-项目概述)
- [2. 架构设计](#2-架构设计)
- [3. 快速开始](#3-快速开始)
- [4. 功能详解](#4-功能详解)
- [5. API参考](#5-api参考)
- [6. 错误码参考](#6-错误码参考)
- [7. 数据库设计](#7-数据库设计)
- [8. 部署指南](#8-部署指南)
- [9. 开发指南](#9-开发指南)
- [10. 安全建议](#10-安全建议)

---

## 1. 项目概述

BDopsFlow 是一个分布式任务调度平台，提供任务调度、数据源查询和权限管理能力。

### 核心能力

| 能力         | 说明                                                                                   |
| ------------ | -------------------------------------------------------------------------------------- |
| 任务调度     | 支持 Cron 定时调度和手动触发，支持 HTTP 和 Shell 两种任务类型                          |
| 数据源查询   | 支持 MySQL、SQLite、Hive、Kyuubi、Spark、Trino、StarRocks、Doris、Rqlite 共 9 种数据源 |
| 接口测试     | 支持 HTTP/gRPC 接口测试，Proto 文件管理，证书管理，断言验证，执行历史，SSRF 防护        |
| 权限管理     | RBAC 角色权限控制，领域隔离实现多租户                                                  |
| 审计日志     | 全量审计所有写操作，中间件+Handler 协作模式                                            |
| 高可用       | 多调度中心实例，Redis 主节点选举，rqlite 分布式数据库                                  |
| Webhook 回调 | 任务事件通知，支持 HMAC 签名验证                                                       |
| SSO 登录     | 支持第三方 SSO 统一认证，RSA 公钥加密传输                                              |

### 技术栈

| 组件         | 技术                                          |
| ------------ | --------------------------------------------- |
| 后端语言     | Go 1.24+                                      |
| 前端框架     | Vue3 + Element Plus                           |
| 数据库       | rqlite（分布式 SQLite，Raft 共识）            |
| 缓存/锁/选举 | Redis 7.0+                                    |
| 通信协议     | gRPC（调度器-执行器）、HTTP REST（前端-API）  |
| 密码加密     | AES-256-GCM（数据源密码）、bcrypt（用户密码） |
| 认证         | JWT Token + API Token                          |

---

## 2. 架构设计

### 2.1 系统架构

BDopsFlow 采用分布式架构，由调度中心（Scheduler）和执行器（Executor）两个核心组件组成。

```
┌─────────────────────────────────────────────────────────────────┐
│                         用户界面层                              │
│                    (Vue3 + Element Plus)                        │
└─────────────────────────────────────────────────────────────────┘
                              │
                              ▼
┌─────────────────────────────────────────────────────────────────┐
│                       调度中心 (Scheduler)                       │
│  ┌─────────────┐  ┌─────────────┐  ┌─────────────┐             │
│  │ HTTP API    │  │ gRPC Server │  │ Cron 调度器 │             │
│  │ (Gin)       │  │             │  │             │             │
│  └─────────────┘  └─────────────┘  └─────────────┘             │
│  ┌─────────────┐  ┌─────────────┐  ┌─────────────┐             │
│  │ 任务服务    │  │ 执行器管理  │  │ 分布式锁    │             │
│  └─────────────┘  └─────────────┘  └─────────────┘             │
│  ┌─────────────┐  ┌─────────────┐  ┌─────────────┐             │
│  │ 权限服务    │  │ RBAC 中间件 │  │ 领域管理    │             │
│  └─────────────┘  └─────────────┘  └─────────────┘             │
│  ┌─────────────┐  ┌─────────────┐  ┌─────────────┐             │
│  │ 审计日志    │  │ 数据源管理  │  │ SQL 查询    │             │
│  └─────────────┘  └─────────────┘  └─────────────┘             │
│  ┌─────────────┐  ┌─────────────┐  ┌─────────────┐             │
│  │ 接口测试    │  │ Proto 管理  │  │ 证书管理    │             │
│  └─────────────┘  └─────────────┘  └─────────────┘             │
└─────────────────────────────────────────────────────────────────┘
         │                    │                    │
         ▼                    ▼                    ▼
┌─────────────┐    ┌─────────────────┐    ┌─────────────┐
│   rqlite    │    │     Redis       │    │  Executor   │
│  (数据库)   │    │ (缓存/锁/选举)  │    │  (执行器)   │
└─────────────┘    └─────────────────┘    └─────────────┘
```

### 2.2 架构特点

1. **完全解耦**：调度中心和执行器独立部署，通过 gRPC 通信
2. **分布式存储**：使用 rqlite 分布式数据库，支持集群部署
3. **高可用**：支持多调度中心实例，通过 Redis 选举主节点
4. **弹性扩展**：执行器可动态注册和下线，自动负载均衡
5. **RBAC 权限**：完整的角色权限控制和多租户隔离
6. **全量审计**：中间件+Handler 协作模式，自动记录所有写操作
7. **数据源查询**：支持 9 种数据源类型，统一 SQL 查询接口

### 2.3 通信机制

#### HTTP API

前端与调度中心通过 HTTP REST API 通信，支持两种认证方式：

**JWT Token（Web 登录）**：

```
请求头: Authorization: Bearer <jwt_token>
```

**API Token（脚本/CI/CD 调用）**：

```
请求头: Authorization: Bearer bdf_xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx
```

> API Token 以 `bdf_` 前缀标识，长期有效，权限与生成用户一致，适用于自动化场景。详见 [4.18 API Token](#418-api-token)。

主要接口分组：

| 路径前缀             | 说明           |
| -------------------- | -------------- |
| `/api/auth/*`        | 认证相关       |
| `/api/tasks/*`       | 任务管理       |
| `/api/executors/*`   | 执行器管理     |
| `/api/logs/*`        | 日志查询       |
| `/api/admin/*`       | 管理员接口     |
| `/api/permissions/*` | 权限相关       |
| `/api/datasources/*` | 数据源管理     |
| `/api/query/*`       | SQL 查询与导出 |
| `/api/interfaces/*`  | 接口测试       |
| `/api/proto-files/*` | Proto 文件管理 |
| `/api/certificates/*`| 证书管理       |

#### gRPC 通信

调度中心与执行器通过 gRPC 双向流通信：

```protobuf
service ExecutorService {
  rpc Register(RegisterRequest) returns (RegisterResponse);
  rpc Heartbeat(HeartbeatRequest) returns (HeartbeatResponse);
  rpc SubscribeTask(SubscribeTaskRequest) returns (stream Task);
  rpc ReportTaskResult(ReportTaskResultRequest) returns (ReportTaskResultResponse);
  rpc ReportTaskLog(ReportTaskLogRequest) returns (ReportTaskLogResponse);
  rpc ReportTaskProgress(ReportTaskProgressRequest) returns (ReportTaskProgressResponse);
  rpc SyncRunningTasks(SyncRunningTasksRequest) returns (SyncRunningTasksResponse);
}
```

### 2.4 中间件链

请求通过以下中间件链依次处理：

```
请求 → CORS → JWT认证 → 审计中间件 → 权限中间件 → Handler
```

**中间件类型**：

| 中间件                                                                    | 说明                                                                            |
| ------------------------------------------------------------------------- | ------------------------------------------------------------------------------- |
| **JWTAuthMiddlewareWithAPIToken**                                          | JWT认证+API Token认证，优先JWT，失败后识别`bdf_`前缀走API Token验证，提取user_id/username/real_name/current_domain_id/auth_type到gin.Context |
| **RequirePermission(permSvc, resource, action)**                          | 权限检查，基于RBAC角色链判断用户是否有指定资源的操作权限                        |
| **RequireSystemAdmin(permChecker)**                                       | 要求系统管理员权限，通过PermissionService.IsSystemAdmin()判断                   |
| **RequireInstancePermission(instPermSvc, resourceType, getID, permType)** | 实例级权限检查，检查用户对数据源/Webhook实例的操作权限                          |
| **DatasourcePermissionMiddleware(instPermChecker, permission)**           | 数据源权限检查，支持query/read/update/delete/download/manage六种权限            |
| **AuditMiddleware(auditService)**                                         | 审计日志记录，自动记录所有POST/PUT/DELETE操作，Handler通过c.Set()补充业务信息   |

### 2.5 JWT Claims 结构

```json
{
  "user_id": 1,
  "username": "admin",
  "real_name": "管理员",
  "current_domain_id": 1,
  "iss": "bdopsflow",
  "exp": 1716422400,
  "iat": 1716336000
}
```

### 2.6 目录结构

**调度中心**：

```
scheduler/
├── cmd/main.go                 # 启动入口
├── internal/
│   ├── config/                 # 配置管理
│   ├── model/                  # 数据模型
│   ├── service/                # 业务逻辑
│   ├── handler/                # HTTP 处理器
│   ├── datasource/             # 数据源管理
│   │   └── driver/             # 数据源驱动（9种）
│   ├── grpcserver/             # gRPC 服务端
│   ├── middleware/             # 中间件（JWT/RBAC/审计）
│   ├── cron/                   # Cron 调度
│   ├── lineage/                # 血缘关系
│   ├── webhook/                # Webhook 服务
│   └── system_config/          # 系统运行时配置
└── pkg/
    ├── election/               # 主节点选举
    └── lock/                   # 分布式锁
```

**执行器**：

```
executor/
├── cmd/main.go                 # 启动入口
└── internal/
    ├── config/                 # 配置管理
    ├── executor/               # 任务执行器
    ├── pool/                   # 协程池
    ├── grpcclient/             # gRPC 客户端
    └── logger/                 # 日志管理
```

---

## 3. 快速开始

### 3.1 环境要求

| 组件    | 版本要求 | 说明                       |
| ------- | -------- | -------------------------- |
| Go      | 1.24+    | 后端语言                   |
| Node.js | 18+      | 前端构建                   |
| Redis   | 7.0+     | 分布式锁、缓存、主节点选举 |
| rqlite  | 8.0+     | 分布式数据库               |
| Docker  | 20.0+    | 容器化部署（可选）         |

### 3.2 启动依赖服务

#### 方式 A：使用 Docker（推荐）

```bash
cd deploy
docker-compose up -d redis rqlite1
sleep 5
curl -XPOST 'http://localhost:4001/db/load?pretty' \
    --data-binary @deploy/schema.sql
```

#### 方式 B：手动启动

```bash
docker run -d --name bdopsflow-redis -p 6379:6379 \
    redis:7-alpine redis-server --appendonly yes

docker run -d --name bdopsflow-rqlite -p 4001:4001 -p 4002:4002 \
    rqlite/rqlite:latest

sleep 5
curl -XPOST 'http://localhost:4001/db/load?pretty' \
    --data-binary @deploy/schema.sql
```

### 3.3 启动调度中心

```bash
cd scheduler
cp config.yaml.example config.yaml
go run ./cmd/main.go
```

验证启动：

```bash
curl http://localhost:8080/health
```

预期响应：

```json
{
  "status": "ok",
  "node_id": "...",
  "is_leader": true,
  "checks": {
    "redis": "ok",
    "database": "ok",
    "tables": "ok",
    "scheduler": "ok"
  }
}
```

### 3.4 启动执行器

```bash
cd executor
cp config.yaml.example config.yaml
go run ./cmd/main.go
```

### 3.5 启动前端

```bash
cd web
npm install
npm run dev
```

访问 <http://localhost:5173，使用默认账号登录：>

- 用户名：`admin`
- 密码：`admin123`

### 3.6 Docker Compose 一键启动

```bash
cd deploy
docker-compose up -d
sleep 15
```

访问地址：

| 服务          | 地址                    |
| ------------- | ----------------------- |
| 前端          | <http://localhost:3000> |
| 调度中心 API  | <http://localhost:8080> |
| 调度中心 gRPC | localhost:50051         |

---

## 4. 功能详解

### 4.1 主节点选举

基于 Redis `SetNX` 原语实现的主节点选举机制，确保只有一个调度器节点执行调度任务。

**选举流程**：

1. 调用 `SetNX` 尝试设置 leader key（`scheduler:leader`，TTL 30秒）
2. 成功成为主节点，触发 `OnAcquire` 回调，启动 Cron 调度器
3. 定期 `Expire` 刷新 TTL 维持领导地位
4. 释放领导权时调用 `Del` 删除 key，触发 `OnRelease`

**使用示例**：

```go
election := election.NewLeaderElection(
    redisClient,
    "bdopsflow:leader",
    nodeID,
    15*time.Second,
)

election.OnAcquire(func() {
    cronScheduler.Start()
})

election.OnRelease(func() {
    fmt.Println("失去主节点地位")
})

election.Start(ctx)
```

### 4.2 分布式任务锁

基于 Redis 的分布式锁，防止任务重复执行。

| 特性     | 说明                                 |
| -------- | ------------------------------------ |
| 锁 Key   | `task:lock:{task_id}:{execution_id}` |
| 锁 TTL   | 60 秒（自动续期）                    |
| 续期间隔 | 每 10 秒（心跳时续期）               |
| 续期条件 | 执行器心跳携带运行中的任务 ID        |

**锁续期机制**：

```
Executor → Heartbeat(running_execution_ids) → Scheduler → Renew Lock TTL
```

**卡死任务检测**：调度中心每 60 秒检测 running 状态的任务，连续 3 次未续期则标记为 failed。

**RedisLock API**：

```
TryLock(ctx) - 非阻塞获取锁
Lock(ctx) - 阻塞获取锁（带重试）
Unlock(ctx) - 释放锁
Renew(ctx) - 续期锁TTL
```

- 锁 Key 格式：`bdopsflow:lock:{name}`
- TTL：60秒，续期间隔10秒

### 4.3 任务调度系统

基于 Robfig Cron 的定时任务调度系统。

**Cron 表达式支持**：

5 字段格式：

```
┌───────────── 分钟 (0-59)
│ ┌───────────── 小时 (0-23)
│ │ ┌───────────── 日期 (1-31)
│ │ │ ┌───────────── 月份 (1-12)
│ │ │ │ ┌───────────── 星期 (0-6, 0=周日)
│ │ │ │ │
* * * * *
```

6 字段格式（秒级）：

```
┌───────────── 秒 (0-59)
│ ┌───────────── 分钟 (0-59)
│ │ ┌───────────── 小时 (0-23)
│ │ │ ┌───────────── 日期 (1-31)
│ │ │ │ ┌───────────── 月份 (1-12)
│ │ │ │ │ ┌───────────── 星期 (0-6, 0=周日)
│ │ │ │ │ │
* * * * * *
```

**调度流程**：

1. 成为主节点后触发 `OnBecomeLeader`
2. 从数据库加载所有启用的任务
3. 使用 `cron.AddFunc` 注册
4. Cron 触发时获取分布式锁防止重复执行
5. 调用 Trigger 触发任务执行

**执行器选择策略**：

1. 过滤在线执行器（心跳在 30 秒内）
2. 过滤有可用容量的执行器
3. 优先选择任务所属领域的执行器
4. 选择当前负载最低的执行器

如果任务配置了 `assigned_executor_id`，则只分发到该执行器。

### 4.4 Webhook 回调系统

灵活的任务事件回调通知系统。

**支持的事件类型**：

| 事件             | 说明         |
| ---------------- | ------------ |
| `task_started`   | 任务开始执行 |
| `task_completed` | 任务执行成功 |
| `task_failed`    | 任务执行失败 |
| `*`              | 所有事件     |

**配置示例**：

```json
{
  "url": "https://api.example.com/webhook",
  "method": "POST",
  "headers": {
    "X-API-Key": "secret-key",
    "Content-Type": "application/json"
  },
  "events": ["task_completed", "task_failed"]
}
```

**发送流程**：

1. 检查事件是否匹配配置
2. 序列化 payload 为 JSON
3. 发送 HTTP 请求
4. 验证响应状态码
5. 失败时按指数退避重试

**HMAC-SHA256 签名验证**：

- 请求头: `X-BDopsFlow-Signature: sha256=<hex_signature>`
- 签名内容: `timestamp.payload_json`
- 验证方式: 接收方使用相同secret计算HMAC-SHA256，比对签名

**推送 payload 格式**：

```json
{
  "event": "task_completed",
  "timestamp": "2026-05-23T10:00:00Z",
  "task": {
    "id": 1,
    "name": "数据同步",
    "type": "http",
    "domain_id": 1
  },
  "execution": {
    "execution_id": "exec-xxx",
    "status": "completed",
    "start_time": "2026-05-23T10:00:00Z",
    "end_time": "2026-05-23T10:00:05Z",
    "output": "...",
    "error": ""
  }
}
```

**重试策略**：失败后指数退避重试，最多3次，间隔1s/2s/4s

### 4.5 血缘关系追踪

追踪任务之间的依赖关系和影响范围。

| 功能         | 说明                         |
| ------------ | ---------------------------- |
| 获取上游血缘 | 查询任务的所有上游依赖       |
| 获取影响范围 | 查询所有依赖该任务的下游任务 |

### 4.6 指标收集系统

收集和管理系统运行时指标，支持 Redis 持久化。

| 指标名                            | 类型      | 描述             |
| --------------------------------- | --------- | ---------------- |
| `bdopsflow:tasks:created`         | Counter   | 任务创建次数     |
| `bdopsflow:tasks:completed`       | Counter   | 任务成功完成次数 |
| `bdopsflow:tasks:failed`          | Counter   | 任务失败次数     |
| `bdopsflow:tasks:running`         | Gauge     | 当前运行任务数   |
| `bdopsflow:executors:online`      | Gauge     | 在线执行器数     |
| `bdopsflow:executors:offline`     | Gauge     | 离线执行器数     |
| `bdopsflow:task:duration_seconds` | Histogram | 任务执行耗时分布 |

### 4.7 RBAC 权限管理

基于纯 RBAC 模型的访问控制系统，支持角色继承、多领域切换和实例级权限控制。

**核心概念**：

| 概念                           | 说明                       |
| ------------------------------ | -------------------------- |
| 用户（User）                   | 系统使用者                 |
| 角色（Role）                   | 权限集合，支持继承         |
| 权限（Permission）             | 资源+操作的组合            |
| 领域（Domain）                 | 资源隔离单位（多租户）     |
| 用户领域（UserDomain）         | 用户与领域的多对多关系     |
| 实例权限（InstancePermission） | 数据源/Webhook的细粒度权限 |

**系统预置角色**：

| 角色                       | 说明                         | 范围     | 继承 |
| -------------------------- | ---------------------------- | -------- | ---- |
| 系统管理员（system_admin） | 系统最高权限，可管理所有资源 | 全局     | 无   |
| 领域管理员（domain_admin） | 领域级管理权限               | 指定领域 | 无   |
| 普通用户（user）           | 基础查看和操作权限           | 指定领域 | 无   |

**权限检查流程**：

```
1. 解析 JWT Token，获取 user_id 和 current_domain_id
2. 通过 user_roles 表查询用户角色（含角色继承链）
3. 通过 role_permissions 表查询角色权限
4. 检查用户是否有请求资源的操作权限
5. 实例级权限：额外检查 datasource_permissions/webhook_permissions 表
6. 特殊规则：system_admin 拥有所有权限，domain_admin 拥有本领域所有权限
```

**资源与操作**：

| 资源       | 支持的操作                                            |
| ---------- | ----------------------------------------------------- |
| dashboard  | read                                                  |
| user       | create, read, update, delete, reset_password, manage  |
| role       | create, read, update, delete, manage                  |
| permission | read                                                  |
| domain     | create, read, update, delete, manage                  |
| executor   | read, assign, online, offline, manage                 |
| task       | create, read, update, delete, trigger, manage         |
| log        | read, delete, manage                                  |
| datasource | create, read, update, delete, query, download, manage |
| webhook    | create, read, update, delete, trigger, manage         |
| api_test   | create, read, update, delete, execute, manage         |
| audit_log  | read, delete, manage                                  |
| config     | read, update, manage                                  |

**菜单权限自动推导**：

前端菜单可见性由用户拥有的资源权限自动推导，无需单独维护 menu 权限：

- 用户对某资源有任意权限 → 显示对应菜单
- 子菜单组：任一子菜单可见则父菜单可见
- 页面内按钮：通过 `hasPermission(resource, action)` 控制显隐

**多领域支持**：

- 用户可属于多个领域（通过 `user_domains` 表关联）
- 登录后自动选中默认领域
- 前端提供领域切换器，切换时刷新权限和新 Token
- 同一用户在不同领域可拥有不同角色

### 4.8 领域隔离

实现多租户资源隔离的机制。

- 所有任务都绑定到领域
- 执行器可分配到一个或多个领域
- 执行器可设置为全局（所有领域可用）
- 用户在不同领域可拥有不同角色

**执行器分配策略**：

1. 优先使用分配给任务领域的执行器
2. 使用全局可用的执行器
3. 选择当前负载最低的执行器

**多领域切换**：

- 用户通过 `user_domains` 表关联多个领域
- 每个用户有一个默认领域（`is_default = true`）
- 前端提供领域切换器（Dropdown），切换时调用 `/api/auth/switch-domain`
- 切换领域后，后端返回新领域下的权限列表和新 Token

**数据源跨领域授权**：

数据源默认按 `domain_id` 隔离，只有当前领域内的数据源可被访问。为满足跨领域取数场景，实例级授权（`bdopsflow_datasource_permissions` 中的**用户、角色或领域**授权）可作为跨领域访问通道：

- 授权对象支持三种：按用户（`user_id`）、按角色（`role_id`）、按领域（`domain_id`）
- 按领域授权表示该领域内所有用户均可访问此数据源；系统管理员可将数据源授权给任意领域，领域管理员只能授权给数据源所属领域
- 跨领域访问仅放行只读类权限（`read` / `query` / `download`），写操作（修改、删除、授权管理）仍限制在数据源所属领域内
- 系统管理员与数据源创建者身份不自动继承跨领域权限，必须显式授权
- 跨领域授权需由系统管理员在权限管理页完成（可直接选择其他领域）
- 查询结果获取/SSE 推送、取消查询、保存 SQL、元数据浏览、连接池查看、缓存清理等关联操作同样遵循跨领域只读规则
- 数据源列表会合并显式授权的跨领域数据源，并标记 `cross_domain`；前端以「跨领域」标签区分
- 仅持有数据源实例授权的用户（本领域无 `datasource` 资源权限）也可看到「SQL 查询 / 查询历史 / 已保存 SQL」菜单，由登录响应中的 `has_datasource_grant` 标记驱动
- 跨领域访问会记录 WARN 日志，并在审计详情中标记 `[跨领域访问]`

### 4.9 数据源查询系统

支持 9 种数据源类型的统一 SQL 查询接口。

| 类型      | 说明                | 连接方式    |
| --------- | ------------------- | ----------- |
| MySQL     | MySQL 数据库        | 直连        |
| SQLite    | SQLite 数据库       | 文件路径    |
| Hive      | Hive 数据仓库       | Thrift 协议 |
| Kyuubi    | Kyuubi SQL 引擎     | Thrift 协议 |
| Spark     | Spark Thrift Server | Thrift 协议 |
| Trino     | Trino 查询引擎      | HTTP REST   |
| StarRocks | StarRocks 数据库    | MySQL 协议  |
| Doris     | Apache Doris        | MySQL 协议  |
| Rqlite    | Rqlite 分布式数据库 | HTTP REST   |

**核心特性**：

- Driver 接口模式：统一接口，各数据源独立实现
- 连接池管理：按 datasource_id 缓存连接，自动生命周期管理
- UseDatabase 模式：查询前切换数据库，查询后恢复，避免并发污染
- SQL 标准化：自动去除末尾分号，兼容 Hive/Spark/Kyuubi Thrift 协议
- 密码加密存储：AES-256-GCM 加密存储数据源密码
- 并发查询控制：单用户和全局并发限制
- 查询结果缓存：Redis 缓存查询结果
- CSV 导出：支持查询结果导出

**查询流程**：

1. 获取数据源连接
2. 保存当前数据库
3. UseDatabase(targetDB) 切换数据库
4. normalizeSQL() 去除末尾分号
5. 执行 SQL 查询
6. UseDatabase(originalDB) 恢复数据库
7. 返回查询结果

**数据源权限**：

| 权限类型 | 说明       |
| -------- | ---------- |
| read     | 查看数据源 |
| query    | 执行查询   |
| download | 导出数据   |
| update   | 修改数据源 |
| delete   | 删除数据源 |

**Driver 接口设计**：

```go
type Driver interface {
    Connect() error
    Close() error
    Ping() error
    GetDatabases() ([]string, error)
    GetTables(database string) ([]string, error)
    GetColumns(database, table string) ([]ColumnInfo, error)
    Query(database, sql string, limit int) (*QueryResult, error)
    UseDatabase(database string) error
}
```

**连接池管理**：

- 按datasource_id缓存连接实例（sync.Map）
- 连接参数：max_idle=5, max_open=10, max_lifetime=1800s
- 健康检查：每300秒检测连接可用性
- 自动关闭：数据源删除时关闭对应连接

**UseDatabase 模式**：

1. 保存当前数据库 `originalDB := currentDB`
2. `UseDatabase(targetDB)` 切换到目标数据库
3. 执行SQL查询
4. `UseDatabase(originalDB)` 恢复原数据库
5. 避免并发查询时数据库上下文污染

**SQL 标准化**：

- 自动去除末尾分号（兼容Hive/Spark/Kyuubi Thrift协议）
- `normalizeSQL(sql)` 函数处理

**密码加密存储**：

- 算法：AES-256-GCM
- 密钥来源：配置文件/环境变量/文件（key_source: direct/env/file）
- 密钥轮换：auto_rotate_days配置自动轮换周期
- 加密流程：plaintext → AES-256-GCM(key, nonce) → base64(nonce+ciphertext+tag)

**并发控制**：

- 单用户限制：max_concurrent_per_user（默认5）
- 全局限制：max_concurrent_global（默认50）
- 实现：Redis INCR/DECR + Lua脚本保证原子性
- 超限返回错误码 17002

**查询缓存**：

- Redis Key: `bdopsflow:query:cache:{datasource_id}:{database}:{sql_hash}`
- TTL: cache_ttl（默认300秒）
- 最大内存: cache_max_size（默认100MB）
- 失效策略：数据源更新时清除相关缓存

**安全控制**：

- SQL注入预防：isSelectOnly检查（仅允许SELECT/SHOW/DESCRIBE/EXPLAIN开头）
- allow_write_sql配置允许写操作
- 查询超时：query_timeout（默认60秒）
- 最大行数：default_limit（默认1000行）
- SQL长度限制：max_sql_length（默认65536字节）
- 单元格大小限制：max_cell_size（默认65536字节）

**内置 Web UI**：

- 调度中心内置 Web UI，可通过系统配置 `web.enabled` 控制是否启用
- 默认值为 `false`，启用后访问根路径 `/` 即可使用内置 Web UI
- 通过 API `PUT /api/admin/system-config/web.enabled` 可动态切换

**查询取消**：

- POST /api/query/cancel/:query_id
- 通过context cancel取消正在执行的查询

**CSV导出**：

- POST /api/query/export
- 最大导出行数：max_export_rows（默认1000行）
- 响应Content-Type: text/csv

**元数据API**：

- GET /api/datasources/:id/metadata
- 返回：databases列表、tables列表、columns列表
- 支持按数据库过滤

### 4.10 接口测试系统

提供 HTTP 和 gRPC 接口测试能力，支持请求配置、断言验证、执行历史、Proto 文件管理和证书管理。

**核心功能**：

| 功能         | 说明                                                                   |
| ------------ | ---------------------------------------------------------------------- |
| HTTP 测试    | 支持 GET/POST/PUT/DELETE/PATCH，自定义 Headers/Params/Body，认证配置   |
| gRPC 测试    | 支持 Unary 调用，Proto 文件解析/反射，TLS/mTLS 安全连接               |
| 断言验证     | 支持状态码、JSON Path、Header 三种断言类型，6 种比较运算符             |
| 执行历史     | 全局执行历史查询，按类型/状态筛选，支持删除                            |
| Proto 管理   | 上传/解析 Proto 文件，服务反射，请求模板生成，消息字段定义             |
| 证书管理     | 管理 CA 证书、客户端证书和私钥，用于 mTLS 连接                         |
| SSRF 防护    | 默认禁止访问内网地址，可通过系统配置动态开启                            |
| cURL 生成    | 将 HTTP 请求配置导出为 cURL 命令                                       |
| 数据隔离     | 测试用例和执行结果按用户隔离（created_by/executed_by）                 |

**HTTP 请求配置**：

| 属性     | 说明                                                    |
| -------- | ------------------------------------------------------- |
| Method   | GET/POST/PUT/DELETE/PATCH                               |
| URL      | 请求地址                                                |
| Headers  | 自定义请求头（Key-Value 列表）                          |
| Params   | 查询参数（Key-Value 列表）                              |
| Body     | 支持 none/json/form-urlencoded/form-multipart/raw/binary |
| Auth     | 支持 none/bearer/basic/apikey 四种认证方式              |
| PreScript| 前置脚本                                                |
| PostScript| 后置脚本（含断言定义）                                 |
| Timeout  | 请求超时时间（毫秒）                                    |

**gRPC 请求配置**：

| 属性            | 说明                                              |
| --------------- | ------------------------------------------------- |
| Address         | gRPC 服务地址（host:port）                        |
| Service         | 服务名称                                          |
| Method          | 方法名称                                          |
| RequestBody     | 请求体 JSON                                       |
| Metadata        | gRPC 元数据（Key-Value 列表）                     |
| TLSMode         | insecure/tls/mtls                                 |
| CertificateID   | 证书 ID（mtls 模式必填）                          |
| ProtoFileID     | Proto 文件 ID（非反射模式必填）                   |
| UseReflection   | 是否使用 Server Reflection 发现服务               |
| Timeout         | 请求超时时间（毫秒）                              |

**断言系统**：

| 断言类型     | 说明               | 比较运算符                                       |
| ------------ | ------------------ | ------------------------------------------------ |
| status_code  | HTTP 状态码断言    | equals/not_equals/contains/gt/lt/exists          |
| json_path    | JSON Path 断言     | equals/not_equals/contains/gt/lt/exists          |
| header       | 响应头断言         | equals/not_equals/contains/exists                |

**SSRF 防护机制**：

- 默认禁止 HTTP/gRPC 执行器访问私有 IP 地址（10.0.0.0/8、172.16.0.0/12、192.168.0.0/16 等）
- 通过系统配置 `api_test.allow_private_network` 可动态开启内网访问
- 配置变更无需重启服务，5 分钟自动生效
- 详见 [配置指南 - 安全配置](./CONFIGURATION.md)

**前端页面结构**：

| 页面         | 路径                     | 说明                       |
| ------------ | ------------------------ | -------------------------- |
| HTTP 测试    | `/interface/http`         | HTTP 接口测试编辑器        |
| gRPC 测试    | `/interface/grpc`         | gRPC 接口测试编辑器        |
| Proto 文件   | `/interface/proto-files`  | Proto 文件管理             |
| 证书管理     | `/interface/certificates` | TLS 证书管理               |
| 执行历史     | `/interface/history`      | 全局执行历史查看           |

**快捷键**：

| 快捷键              | 说明               |
| ------------------- | ------------------ |
| Ctrl+Enter/Cmd+Enter| 执行当前请求       |
| Ctrl+S/Cmd+S        | 保存当前测试用例   |

### 4.11 审计日志系统

全量审计所有写操作（POST/PUT/DELETE），采用中间件+Handler 协作模式。

**工作流程**：

```
请求 → JWT认证中间件 → 审计中间件 → RBAC中间件 → Handler
                                    │                │
                                    │   c.Next()     │ c.Set("audit_*")
                                    │◄───────────────│
                                    ▼
                          resolveAuditInfo() + Handler覆盖
                                    │
                                    ▼
                          异步写入审计日志（goroutine）
```

**审计操作类型**：

| 操作            | 说明          | 触发路径                                        |
| --------------- | ------------- | ----------------------------------------------- |
| create          | 创建资源      | POST /api/tasks, POST /api/datasources 等       |
| update          | 更新资源      | PUT /api/tasks/:id, PUT /api/datasources/:id 等 |
| delete          | 删除资源      | DELETE /api/tasks/:id 等                        |
| login           | 用户登录      | POST /api/auth/login                            |
| register        | 用户注册      | POST /api/auth/register                         |
| trigger         | 触发任务      | POST /api/tasks/:id/trigger                     |
| assign          | 分配角色/权限 | POST /api/admin/users/:id/roles                 |
| reset_password  | 重置密码      | POST /api/admin/users/:id/reset-password        |
| online          | 执行器上线    | POST /api/executors/:name/online                |
| offline         | 执行器下线    | POST /api/executors/:name/offline               |
| test_connection | 测试连接      | POST /api/datasources/test                      |
| config_change   | 配置变更      | PUT /api/admin/system-config/:key               |
| execute         | 执行查询      | POST /api/query/execute                         |
| export          | 导出数据      | POST /api/query/export                          |
| generate        | 生成API Token | POST /api/auth/api-token                        |
| reveal          | 查看API Token | GET /api/auth/api-token/reveal                  |
| revoke          | 吊销API Token | DELETE /api/auth/api-token                      |

**定时清理**：每 24 小时自动清理过期审计日志，默认保留 90 天。

**中间件+Handler协作模式详细流程**：

```
1. 审计中间件（c.Next()前）：
   - 解析JWT获取user_id, username, role, domain_id
   - 记录request_method, request_path, ip_address, user_agent

2. Handler处理业务逻辑：
   - c.Set("audit_action", "create")      // 覆盖默认action
   - c.Set("audit_resource_id", "123")     // 资源ID
   - c.Set("audit_resource_name", "任务A") // 资源名称
   - c.Set("audit_detail", "创建HTTP任务")  // 操作详情

3. 审计中间件（c.Next()后）：
   - resolveAuditInfo()：合并中间件和Handler设置的审计信息
   - Handler设置的值优先级高于中间件默认值
   - 启动goroutine异步写入审计日志
```

**路由匹配规则**：

- 精确匹配：routeAuditRules（如 `/api/tasks` → resource=task, action=create）
- 前缀匹配：routePrefixRules（如 `/api/tasks/` → resource=task）
- 动态参数：自动提取路径中的ID作为resource_id

### 4.12 SSO 登录

支持第三方 SSO 统一认证登录。

**核心流程**：

```
用户访问 /login
  │
  ├─ SSO 模式（默认）
  │   前端用 SSO 公钥加密密码
  │   → POST /api/auth/sso-login
  │   → 后端转发到 SSO 服务验证
  │   → 验证成功：查找/创建本地用户 → 生成 JWT → 登录成功
  │
  └─ 本地模式（isSso=false）
      前端用本地公钥加密密码
      → POST /api/auth/login
      → 后端本地 RSA 解密 + bcrypt 校验
      → 登录成功/失败
```

**SSO 用户处理**：

- SSO 验证成功后，查找本地数据库是否已有该用户
- 已有用户：更新 `last_login_at`，生成 JWT
- 新用户：自动创建（角色为 `user`，无本地密码），生成 JWT

**两套 RSA 密钥**：

| 配置                                 | 用途               | 来源                      |
| ------------------------------------ | ------------------ | ------------------------- |
| `rsa.public_key` / `rsa.private_key` | 本地登录密码加解密 | `./scheduler keygen` 生成 |
| `sso.public_key`                     | SSO 登录密码加密   | SSO 服务方提供            |

**SSO响应处理**：

| SSO响应码 | 含义          | 处理方式                      |
| --------- | ------------- | ----------------------------- |
| 3000      | 认证成功      | 查找/创建本地用户，生成JWT    |
| 3001      | 认证失败      | 返回SSO错误信息               |
| 网络错误  | SSO服务不可用 | 返回"SSO登录失败，请稍后再试" |

**SSO自动创建用户规则**：

| 字段      | 来源             |
| --------- | ---------------- |
| username  | SSO loginName    |
| real_name | SSO idCardName   |
| phone     | SSO mobileNo     |
| email     | SSO email        |
| role      | 固定为 user      |
| password  | 空（无本地密码） |

### 4.13 故障恢复机制

当新调度器成为主节点时的完整任务恢复系统。

**恢复流程**：

1. 标记为新 Leader
2. 恢复正在执行的任务（`RecoverRunningTasksOnBecomeLeader`）
3. 同步执行器状态（执行器下次心跳时发送详细任务状态）
4. 更新任务锁

**任务恢复逻辑**：

1. 查询所有 `status = 'running'` 的任务
2. 验证执行器状态（离线 → 标记任务失败）
3. 验证任务锁（锁不存在 → 标记任务失败）
4. 检查任务超时（超时 → 标记任务失败）
5. 刷新任务锁
6. 添加恢复日志（Redis 去重）

**卡死任务检测**：

- 调度中心每60秒扫描所有running状态的任务
- 检查任务锁是否存在（Redis GET task:lock:{task_id}:{execution_id}）
- 连续3次未续期（锁不存在）→ 标记任务为failed
- 添加恢复日志（Redis去重，避免重复写入）

**清理例程**：

| 清理任务       | 执行间隔 | 说明                        |
| -------------- | -------- | --------------------------- |
| 卡死任务检测   | 60秒     | 检查running任务的锁是否存在 |
| 死亡任务清理   | 60秒     | 清理执行器离线且超时的任务  |
| 离线执行器清理 | 120秒    | 清理长时间无心跳的执行器    |
| 过期锁清理     | 300秒    | 清理残留的任务锁            |
| 审计日志清理   | 24小时   | 清理超过保留天数的审计日志  |

### 4.14 执行器管理

**注册流程**：执行器启动后通过 gRPC 向调度中心注册，提供名称、地址和容量。

**心跳机制**：

| 参数     | 值                                                 |
| -------- | -------------------------------------------------- |
| 心跳间隔 | 10 秒                                              |
| 离线检测 | 60 秒无心跳标记为 offline                          |
| 心跳内容 | executor_name, current_load, running_execution_ids |

**容量管理**：支持动态调整执行器容量，调度中心通过心跳响应下发目标容量。

### 4.15 实时日志系统

**日志传输链路**：

```
Executor → gRPC ReportTaskLog → Scheduler → Redis Pub/Sub → SSE → Frontend
```

**gRPC 日志传输**：

- 执行器实时捕获任务stdout/stderr
- 通过gRPC流式传输到调度中心
- 调度中心写入数据库并发布到Redis channel

**SSE 实时推送**：

- GET /api/logs/stream
- Content-Type: text/event-stream
- 事件格式: `data: {"execution_id":"xxx","level":"info","message":"...","time":"..."}`
- 支持按execution_id过滤

**日志去重**：

- Redis Set: `bdopsflow:recovery:log:{execution_id}`
- 恢复日志写入前检查是否已存在
- 避免故障恢复时重复写入日志

**前端日志展示**：

- LogViewer组件：实时滚动显示
- 日志级别过滤（info/warn/error）
- 自动滚动到底部
- 支持暂停/恢复滚动

### 4.16 RSA 密码加密

**密钥生成**：

```bash
./scheduler keygen
# 输出: rsa_public_key 和 rsa_private_key（Base64编码PKCS#8格式，不含PEM头尾）
```

**密码传输流程**：

```
1. 前端获取公钥: GET /api/auth/public-key
2. 前端RSA公钥加密密码: rsaEncrypt(password, publicKey)
3. 提交加密密码: POST /api/auth/login {password: "encrypted..."}
4. 后端RSA私钥解密: rsaDecrypt(encryptedPassword, privateKey)
5. 后端bcrypt校验: bcrypt.CompareHashAndPassword(hash, decryptedPassword)
```

**配置密码加密CLI**：

```bash
# 加密配置文件中的密码
./scheduler encrypt-password --key <public_key> <plaintext>

# 解密配置文件中的密码
./scheduler decrypt-password --key <private_key> <ciphertext>
```

### 4.17 执行器任务执行

执行器支持 HTTP 和 Shell 两种任务类型，通过 goroutine 池控制并发执行。

**HTTP 任务**：

| 属性     | 说明                             |
| -------- | -------------------------------- |
| 支持方法 | GET/POST/PUT/DELETE/PATCH        |
| 请求头   | 自定义 HTTP headers（JSON 格式） |
| 请求体   | 支持 JSON/FORM                   |
| 超时     | 可配置（默认 60 秒）             |
| 成功判断 | HTTP 状态码 2xx                  |
| 重定向   | 自动跟随                         |

**Shell 任务**：

| 属性     | 说明                   |
| -------- | ---------------------- |
| 执行方式 | /bin/sh -c "script"    |
| 超时     | 可配置（默认 60 秒）   |
| 输出     | stdout/stderr 实时采集 |
| 退出码   | 0=成功，非0=失败       |

**任务池**：

- goroutine 池控制并发
- 容量由执行器配置的 capacity 决定
- 超出容量时任务排队等待

**gRPC 重连**：

- 初始连接失败时指数退避重试
- 运行中断连时自动重连
- 支持多调度器地址（SchedulerAddrs 优先于 SchedulerAddr）

### 4.18 API Token

API Token 是长期有效的认证凭证，适用于脚本、CI/CD 管道、自动化运维等非交互式场景。Token 权限与生成用户一致，支持审计追踪。

**核心特性**：

| 特性       | 说明                                              |
| ---------- | ------------------------------------------------- |
| 格式       | `bdf_` + 32字节随机hex，总长 67 字符              |
| 有效性     | 长期有效，不过期，用户主动吊销                     |
| 数量限制   | 每用户仅一个 Token，重新生成替换旧的               |
| 认证方式   | 复用 Bearer Token 方式，中间件自动识别 `bdf_` 前缀 |
| 权限       | 与生成用户一致，用户禁用时 Token 自动失效          |
| 存储       | RSA 加密存储，复用项目现有 RSA 密钥对              |
| 审计       | 生成、查看、吊销操作均记录审计日志                 |

**生成 Token**：

1. 登录系统，进入「个人设置」页面
2. 在 API Token 卡片中点击「生成 Token」
3. 确认后系统生成 Token，默认遮掩显示
4. 点击「查看」可查看明文，点击「复制」复制到剪贴板

**使用 API Token 调用接口示例**：

```bash
# 查询任务列表
curl -X GET http://localhost:8080/api/tasks \
  -H "Authorization: Bearer bdf_a1b2c3d4e5f6a7b8c9d0e1f2a3b4c5d6e7f8a9b0c1d2e3f4a5b6c7d8"

# 手动触发任务
curl -X POST http://localhost:8080/api/tasks/1/trigger \
  -H "Authorization: Bearer bdf_a1b2c3d4e5f6a7b8c9d0e1f2a3b4c5d6e7f8a9b0c1d2e3f4a5b6c7d8"

# 执行 SQL 查询
curl -X POST http://localhost:8080/api/query/execute \
  -H "Authorization: Bearer bdf_a1b2c3d4e5f6a7b8c9d0e1f2a3b4c5d6e7f8a9b0c1d2e3f4a5b6c7d8" \
  -H "Content-Type: application/json" \
  -d '{"datasource_id": 1, "database": "mydb", "sql": "SELECT * FROM users LIMIT 10"}'

# 通过 URL 参数传递 Token（适用于浏览器场景）
curl -X GET "http://localhost:8080/api/tasks?token=bdf_a1b2c3d4e5f6a7b8c9d0e1f2a3b4c5d6e7f8a9b0c1d2e3f4a5b6c7d8"
```

**Python 调用示例**：

```python
import requests

API_URL = "http://localhost:8080"
API_TOKEN = "bdf_a1b2c3d4e5f6a7b8c9d0e1f2a3b4c5d6e7f8a9b0c1d2e3f4a5b6c7d8"

headers = {"Authorization": f"Bearer {API_TOKEN}"}

# 获取任务列表
resp = requests.get(f"{API_URL}/api/tasks", headers=headers)
tasks = resp.json()["data"]
print(f"任务数量: {len(tasks)}")

# 触发任务执行
resp = requests.post(f"{API_URL}/api/tasks/1/trigger", headers=headers)
print(f"触发结果: {resp.json()}")
```

**Go 调用示例**：

```go
package main

import (
	"fmt"
	"io"
	"net/http"
)

func main() {
	apiURL := "http://localhost:8080"
	apiToken := "bdf_a1b2c3d4e5f6a7b8c9d0e1f2a3b4c5d6e7f8a9b0c1d2e3f4a5b6c7d8"

	req, _ := http.NewRequest("GET", apiURL+"/api/tasks", nil)
	req.Header.Set("Authorization", "Bearer "+apiToken)

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		panic(err)
	}
	defer resp.Body.Close()

	body, _ := io.ReadAll(resp.Body)
	fmt.Println(string(body))
}
```

**CI/CD 集成示例（GitHub Actions）**：

```yaml
name: Trigger Task
on:
  push:
    branches: [main]

jobs:
  trigger:
    runs-on: ubuntu-latest
    steps:
      - name: Trigger BDopsFlow Task
        env:
          API_TOKEN: ${{ secrets.BDOPSFLOW_API_TOKEN }}
        run: |
          curl -X POST https://bdopsflow.example.com/api/tasks/1/trigger \
            -H "Authorization: Bearer $API_TOKEN"
```

**安全注意事项**：

- Token 仅在生成时显示明文，后续可通过「查看」按钮获取
- 重新生成 Token 会使旧 Token 立即失效
- 吊销 Token 后所有使用该 Token 的请求将返回 401
- 每次「查看」Token 明文都会记录审计日志
- 建议将 Token 存储在环境变量或密钥管理服务中，不要硬编码在代码中

---

## 5. API参考

### 5.1 通用说明

**基础 URL**：`http://localhost:8080`

**认证方式**：除登录和注册接口外，所有接口需携带 JWT Token：

```
Authorization: Bearer <token>
```

**通用响应格式**：

成功响应：

```json
{
  "code": 0,
  "status": "success",
  "message": "success",
  "data": {}
}
```

错误响应：

```json
{
  "code": 400,
  "status": "error",
  "message": "错误信息描述",
  "data": null
}
```

### 5.2 认证接口

| 方法 | 路径                        | 说明             | 权限     |
| ---- | --------------------------- | ---------------- | -------- |
| POST | `/api/auth/login`           | 用户登录         | 公开     |
| POST | `/api/auth/sso-login`       | SSO 登录         | 公开     |
| POST | `/api/auth/register`        | 用户注册         | 配置控制 |
| GET  | `/api/auth/public-key`      | 获取公钥         | 公开     |
| GET  | `/api/auth/current`         | 获取当前用户     | 已登录   |
| PUT  | `/api/auth/profile`         | 更新当前用户信息 | 已登录   |
| POST | `/api/auth/change-password` | 修改当前用户密码 | 已登录   |
| POST | `/api/auth/switch-domain`   | 切换领域         | 已登录   |
| POST | `/api/auth/api-token`       | 生成/重新生成 API Token | 已登录 |
| GET  | `/api/auth/api-token`       | 获取 API Token 信息     | 已登录 |
| GET  | `/api/auth/api-token/reveal`| 查看 API Token 明文     | 已登录 |
| DELETE | `/api/auth/api-token`     | 吊销 API Token          | 已登录 |

> 注册接口仅在配置 `app.allow_register: true` 时可用，生产环境默认关闭。

### 5.3 任务接口

| 方法   | 路径                                      | 说明             | 权限                      |
| ------ | ----------------------------------------- | ---------------- | ------------------------- |
| GET    | `/api/tasks`                              | 获取任务列表     | 已登录                    |
| POST   | `/api/tasks`                              | 创建任务         | system_admin/domain_admin |
| GET    | `/api/tasks/:id`                          | 获取任务详情     | 已登录                    |
| PUT    | `/api/tasks/:id`                          | 更新任务         | system_admin/domain_admin |
| DELETE | `/api/tasks/:id`                          | 删除任务         | system_admin              |
| POST   | `/api/tasks/:id/trigger`                  | 手动触发任务     | system_admin/domain_admin |
| GET    | `/api/tasks/:id/executions`               | 获取任务执行历史 | 已登录                    |
| GET    | `/api/tasks/executions/:executionId/logs` | 获取执行日志     | 已登录                    |

**HTTP 任务配置**：

```json
{
  "url": "https://api.example.com/endpoint",
  "method": "GET",
  "headers": { "Authorization": "Bearer token" },
  "body": "{}",
  "timeout": 10000
}
```

**Shell 任务配置**：

```json
{
  "script": "echo 'Hello World'"
}
```

### 5.4 执行器接口

| 方法   | 路径                                      | 说明                 | 权限                            |
| ------ | ----------------------------------------- | -------------------- | ------------------------------- |
| GET    | `/api/executors`                          | 获取执行器列表       | 已登录                          |
| GET    | `/api/executors/:name`                    | 获取执行器详情       | 已登录                          |
| POST   | `/api/executors/:name/online`             | 标记执行器在线       | system_admin                    |
| POST   | `/api/executors/:name/offline`            | 标记执行器离线       | system_admin                    |
| PUT    | `/api/executors/:name/capacity`           | 更新执行器容量       | system_admin                    |
| DELETE | `/api/executors/:name`                    | 删除执行器           | system_admin                    |
| GET    | `/api/executors/:name/domains`            | 获取执行器领域分配   | system_admin                    |
| POST   | `/api/executors/:name/domains`            | 分配执行器领域       | system_admin                    |
| DELETE | `/api/executors/:name/domains/:domain_id` | 移除执行器领域       | system_admin                    |
| GET    | `/api/executors/:name/tasks`              | 获取执行器已分配任务 | admin/system_admin/domain_admin |
| GET    | `/api/executors/:name/can-delete`         | 检查执行器是否可删除 | 已登录                          |

### 5.5 日志接口

| 方法   | 路径                     | 说明             | 权限   |
| ------ | ------------------------ | ---------------- | ------ |
| GET    | `/api/logs`              | 获取执行日志列表 | 已登录 |
| GET    | `/api/logs/stats`        | 获取执行统计     | 已登录 |
| DELETE | `/api/logs/:id`          | 删除执行记录     | 已登录 |
| POST   | `/api/logs/batch-delete` | 批量删除执行记录 | 已登录 |
| GET    | `/api/logs/stream`       | 日志流（SSE）    | 已登录 |

### 5.6 仪表盘接口

| 方法 | 路径                              | 说明           | 权限         |
| ---- | --------------------------------- | -------------- | ------------ |
| GET  | `/api/dashboard/stats`            | 获取统计数据   | 已登录       |
| GET  | `/api/dashboard/trends`           | 获取趋势数据   | 已登录       |
| GET  | `/api/dashboard/health`           | 健康检查       | 已登录       |
| GET  | `/api/dashboard/scheduler/status` | 获取调度器状态 | 已登录       |
| POST | `/api/dashboard/scheduler/pause`  | 暂停调度器     | system_admin |
| POST | `/api/dashboard/scheduler/resume` | 恢复调度器     | system_admin |

### 5.7 管理员接口

#### 用户管理

| 方法   | 路径                                  | 说明               | 权限                      |
| ------ | ------------------------------------- | ------------------ | ------------------------- |
| GET    | `/api/admin/users`                    | 获取用户列表       | system_admin              |
| GET    | `/api/admin/users/by-domain`          | 按领域获取用户列表 | system_admin/domain_admin |
| GET    | `/api/admin/users/:id`                | 获取用户详情       | system_admin              |
| POST   | `/api/admin/users`                    | 创建用户           | system_admin              |
| PUT    | `/api/admin/users/:id`                | 更新用户           | system_admin/domain_admin |
| DELETE | `/api/admin/users/:id`                | 删除用户           | system_admin              |
| GET    | `/api/admin/users/:id/roles`          | 获取用户角色       | system_admin              |
| POST   | `/api/admin/users/:id/roles`          | 分配用户角色       | system_admin              |
| POST   | `/api/admin/users/:id/domains`        | 分配用户领域       | system_admin              |
| POST   | `/api/admin/users/:id/reset-password` | 重置用户密码       | system_admin/domain_admin |

#### 角色管理

| 方法   | 路径                               | 说明         | 权限         |
| ------ | ---------------------------------- | ------------ | ------------ |
| GET    | `/api/admin/roles`                 | 获取角色列表 | system_admin |
| GET    | `/api/admin/roles/:id`             | 获取角色详情 | system_admin |
| POST   | `/api/admin/roles`                 | 创建角色     | system_admin |
| PUT    | `/api/admin/roles/:id`             | 更新角色     | system_admin |
| DELETE | `/api/admin/roles/:id`             | 删除角色     | system_admin |
| GET    | `/api/admin/roles/:id/permissions` | 获取角色权限 | system_admin |
| POST   | `/api/admin/roles/:id/permissions` | 分配角色权限 | system_admin |

#### 领域管理

| 方法   | 路径                     | 说明         | 权限         |
| ------ | ------------------------ | ------------ | ------------ |
| GET    | `/api/admin/domains`     | 获取领域列表 | system_admin |
| POST   | `/api/admin/domains`     | 创建领域     | system_admin |
| PUT    | `/api/admin/domains/:id` | 更新领域     | system_admin |
| DELETE | `/api/admin/domains/:id` | 删除领域     | system_admin |

#### 权限管理

| 方法 | 路径                     | 说明         | 权限         |
| ---- | ------------------------ | ------------ | ------------ |
| GET  | `/api/admin/permissions` | 获取所有权限 | system_admin |

### 5.8 数据源接口

| 方法   | 路径                                        | 说明                 | 权限                      |
| ------ | ------------------------------------------- | -------------------- | ------------------------- |
| GET    | `/api/datasources`                          | 获取数据源列表       | 已登录                    |
| GET    | `/api/datasources/types`                    | 获取支持的数据源类型 | 已登录                    |
| POST   | `/api/datasources`                          | 创建数据源           | system_admin/domain_admin |
| GET    | `/api/datasources/:id`                      | 获取数据源详情       | datasource read           |
| PUT    | `/api/datasources/:id`                      | 更新数据源           | datasource update         |
| DELETE | `/api/datasources/:id`                      | 删除数据源           | datasource delete         |
| POST   | `/api/datasources/test`                     | 测试连接(参数)       | system_admin/domain_admin |
| POST   | `/api/datasources/:id/test`                 | 测试连接(ID)         | datasource read           |
| POST   | `/api/datasources/:id/permissions`          | 授权数据源权限       | system_admin/domain_admin |
| PUT    | `/api/datasources/:id/permissions/:perm_id` | 更新数据源权限       | system_admin/domain_admin |
| DELETE | `/api/datasources/:id/permissions/:perm_id` | 撤销数据源权限       | system_admin/domain_admin |
| GET    | `/api/datasources/:id/permissions`          | 获取数据源权限列表   | datasource manage         |
| GET    | `/api/datasources/:id/metadata`             | 获取数据源元数据     | datasource query          |

### 5.9 查询接口

| 方法   | 路径                              | 说明              | 权限                |
| ------ | --------------------------------- | ----------------- | ------------------- |
| POST   | `/api/query/execute`              | 执行SQL查询       | datasource query    |
| POST   | `/api/query/cancel/:query_id`     | 取消查询          | datasource query    |
| POST   | `/api/query/export`               | 导出CSV           | datasource download |
| GET    | `/api/query/history`              | 获取查询历史      | 已登录              |
| DELETE | `/api/query/history/:id`          | 删除查询历史      | 已登录              |
| POST   | `/api/query/history/batch-delete` | 批量删除查询历史  | 已登录              |
| GET    | `/api/query/saved-sql`            | 获取保存的SQL列表 | 已登录              |
| POST   | `/api/query/saved-sql`            | 保存SQL           | 已登录              |
| DELETE | `/api/query/saved-sql/:id`        | 删除保存的SQL     | 已登录              |

### 5.10 Webhook接口

| 方法   | 路径                     | 说明              | 权限                            |
| ------ | ------------------------ | ----------------- | ------------------------------- |
| GET    | `/api/webhooks`          | 获取 Webhook 列表 | 已登录                          |
| POST   | `/api/webhooks`          | 创建 Webhook      | system_admin/domain_admin       |
| GET    | `/api/webhooks/:id`      | 获取 Webhook 详情 | 已登录                          |
| PUT    | `/api/webhooks/:id`      | 更新 Webhook      | system_admin/domain_admin       |
| DELETE | `/api/webhooks/:id`      | 删除 Webhook      | system_admin                    |
| POST   | `/api/webhooks/:id/test` | 测试 Webhook      | admin/system_admin/domain_admin |

### 5.11 接口测试接口

#### 测试用例管理

| 方法   | 路径                              | 说明             | 权限                  |
| ------ | --------------------------------- | ---------------- | --------------------- |
| GET    | `/api/interfaces`                 | 获取测试用例列表 | api_test read         |
| POST   | `/api/interfaces`                 | 创建测试用例     | api_test create       |
| GET    | `/api/interfaces/:id`             | 获取测试用例详情 | api_test read         |
| PUT    | `/api/interfaces/:id`             | 更新测试用例     | api_test update       |
| DELETE | `/api/interfaces/:id`             | 删除测试用例     | api_test delete       |

#### 测试执行

| 方法 | 路径                              | 说明               | 权限                  |
| ---- | --------------------------------- | ------------------ | --------------------- |
| POST | `/api/interfaces/execute`         | 执行临时测试       | api_test execute      |
| POST | `/api/interfaces/:id/execute`     | 执行已保存的测试   | api_test execute      |
| POST | `/api/interfaces/generate-curl`   | 生成 cURL 命令     | api_test execute      |

**执行临时测试请求体**：

```json
{
  "type": "http",
  "config": "{\"method\":\"GET\",\"url\":\"https://api.example.com/users\"}",
  "save_result": true,
  "assertions": [
    {"type": "status_code", "target": "", "operator": "equals", "expected": "200"}
  ]
}
```

**执行已保存测试请求体**：

```json
{
  "assertions": [
    {"type": "json_path", "target": "$.code", "operator": "equals", "expected": "0"}
  ]
}
```

#### 执行结果

| 方法   | 路径                              | 说明               | 权限                  |
| ------ | --------------------------------- | ------------------ | --------------------- |
| GET    | `/api/interfaces/results`         | 获取全局执行历史   | api_test read         |
| GET    | `/api/interfaces/:id/results`     | 获取指定测试历史   | api_test read         |
| DELETE | `/api/interfaces/results/:id`     | 删除执行结果       | api_test delete       |

**全局执行历史查询参数**：

| 参数      | 类型   | 说明                          |
| --------- | ------ | ----------------------------- |
| type      | string | 测试类型过滤（http/grpc）     |
| page      | int    | 页码，默认 1                  |
| page_size | int    | 每页条数，默认 20             |

### 5.12 Proto 文件接口

| 方法   | 路径                              | 说明             | 权限                  |
| ------ | --------------------------------- | ---------------- | --------------------- |
| GET    | `/api/proto-files`                | 获取 Proto 文件列表 | api_test read       |
| POST   | `/api/proto-files`                | 创建 Proto 文件  | api_test create       |
| GET    | `/api/proto-files/:id`            | 获取 Proto 文件详情 | api_test read       |
| PUT    | `/api/proto-files/:id`            | 更新 Proto 文件  | api_test update       |
| DELETE | `/api/proto-files/:id`            | 删除 Proto 文件  | api_test delete       |
| POST   | `/api/proto-files/parse`          | 解析 Proto 文件  | api_test execute      |
| POST   | `/api/proto-files/reflect`        | 服务反射发现     | api_test execute      |
| POST   | `/api/proto-files/template`       | 生成请求模板     | api_test execute      |
| POST   | `/api/proto-files/fields`         | 获取消息字段定义 | api_test execute      |

### 5.13 证书管理接口

| 方法   | 路径                              | 说明             | 权限                  |
| ------ | --------------------------------- | ---------------- | --------------------- |
| GET    | `/api/certificates`               | 获取证书列表     | api_test read         |
| POST   | `/api/certificates`               | 创建证书         | api_test create       |
| GET    | `/api/certificates/:id`           | 获取证书详情     | api_test read         |
| PUT    | `/api/certificates/:id`           | 更新证书         | api_test update       |
| DELETE | `/api/certificates/:id`           | 删除证书         | api_test delete       |

### 5.14 审计日志接口

| 方法 | 路径                              | 说明             | 权限         |
| ---- | --------------------------------- | ---------------- | ------------ |
| GET  | `/api/admin/audit-logs`           | 获取审计日志列表 | system_admin |
| GET  | `/api/admin/audit-logs/stats`     | 获取审计日志统计 | system_admin |
| POST | `/api/admin/audit-logs/clean`     | 清理过期审计日志 | system_admin |
| GET  | `/api/admin/audit-logs/retention` | 获取保留天数     | system_admin |
| PUT  | `/api/admin/audit-logs/retention` | 更新保留天数     | system_admin |

### 5.15 系统配置接口

| 方法 | 路径                            | 说明             | 权限         |
| ---- | ------------------------------- | ---------------- | ------------ |
| GET  | `/api/admin/system-config`      | 获取系统配置列表 | system_admin |
| PUT  | `/api/admin/system-config/:key` | 更新系统配置     | system_admin |

### 5.16 企业微信接口

| 方法 | 路径                           | 说明                            | 权限 |
| ---- | ------------------------------ | ------------------------------- | ---- |
| POST | `/api/wecom/task/:wx_group_id` | 发送任务执行通知到企业微信群    | 无   |
| POST | `/api/wecom/app-message`       | 发送应用消息给指定用户          | 无   |
| POST | `/api/wecom/robot/image`       | 发送群机器人图片消息            | 无   |
| POST | `/api/wecom/robot/text-people` | 发送群机器人文本消息（可@用户） | 无   |
| POST | `/api/wecom/robot/markdown`    | 发送群机器人markdown消息        | 无   |
| POST | `/api/wecom/chat/markdown`     | 发送群聊markdown消息            | 无   |
| POST | `/api/wecom/chat/create`       | 创建企业微信群聊                | 无   |
| GET  | `/api/wecom/chat/:chat_id`     | 获取群聊信息                    | 无   |
| PUT  | `/api/wecom/chat/update`       | 修改群聊（成员/名称/群主）      | 无   |

#### 5.16.1 发送任务执行通知

**请求路径**：`POST /api/wecom/task/:wx_group_id`

**请求体**：

```json
{
  "delivery_id": "del-xxx",
  "event": "task_completed",
  "execution": {
    "duration_ms": 5000,
    "error": "",
    "id": "exec-xxx",
    "output": "执行结果...",
    "status": "success"
  },
  "task": {
    "id": 1,
    "name": "数据同步任务",
    "type": "http"
  },
  "timestamp": 1716422400
}
```

**响应**：

```json
{
  "code": 200,
  "message": "message sent successfully"
}
```

#### 5.16.2 发送应用消息

**请求路径**：`POST /api/wecom/app-message`

**请求体**：

```json
{
  "agent_id": 1000027,
  "msg_type": "text",
  "msg_content": "Hello World",
  "phone_num_list": ["13800138000", "13900139000"]
}
```

#### 5.16.3 发送群机器人图片消息

**请求路径**：`POST /api/wecom/robot/image`

**请求体**：

```json
{
  "group_id": "group123",
  "image_base64": "base64_encoded_image_data"
}
```

#### 5.16.4 发送群机器人文本消息（可@用户）

**请求路径**：`POST /api/wecom/robot/text`

**请求体**：

```json
{
  "group_id": "group123",
  "msg": "提醒：任务执行完成",
  "phone_number": "13800138000"
}
```

#### 5.16.5 发送群机器人markdown消息

**请求路径**：`POST /api/wecom/robot/markdown`

**请求体**：

```json
{
  "group_id": "group123",
  "msg": "### 通知\n\n**任务执行完成**\n\n- 状态：成功\n- 耗时：5秒"
}
```

**响应**：

```json
{
  "code": 200,
  "message": "robot markdown message sent successfully"
}
```

#### 5.16.6 发送群聊markdown消息

**请求路径**：`POST /api/wecom/chat/markdown`

**请求体**：

```json
{
  "chat_id": "chat123",
  "msg": "### 通知\n\n任务执行完成"
}
```

#### 5.16.7 创建企业微信群聊

**请求路径**：`POST /api/wecom/chat/create`

**请求体**：

```json
{
  "chat_name": "项目讨论群",
  "user_list": ["user1", "user2", "user3"]
}
```

**响应**：

```json
{
  "code": 200,
  "message": "chat group created successfully",
  "data": {
    "chatid": "chat123",
    "retCode": "0000",
    "retMsg": "success"
  }
}
```

#### 5.16.8 获取群聊信息

**请求路径**：`GET /api/wecom/chat/:chat_id`

**响应**：

```json
{
  "code": 200,
  "message": "success",
  "data": {
    "chatid": "chat123",
    "name": "项目讨论群",
    "owner": "user1",
    "userlist": ["user1", "user2", "user3"]
  }
}
```

#### 5.16.9 修改群聊

**请求路径**：`PUT /api/wecom/chat/update`

**请求体**：

```json
{
  "chat_id": "chat123",
  "owner_id": "user1",
  "add_user_list": ["user4"],
  "del_user_list": ["user3"],
  "chat_name": "新项目讨论群"
}
```

**响应**：

```json
{
  "code": 200,
  "message": "chat group updated successfully",
  "data": {
    "retCode": "0000",
    "retMsg": "success"
  }
}
```

### 5.17 公共接口

| 方法 | 路径                | 说明        | 权限 |
| ---- | ------------------- | ----------- | ---- |
| GET  | `/health`           | 健康检查    | 无   |
| GET  | `/`                 | 内置 Web UI | 无   |
| GET  | `/assets/*filepath` | 静态资源    | 无   |

---

## 6. 错误码参考

### 6.1 通用错误码

| 错误码 | 常量名              | 说明                          |
| ------ | ------------------- | ----------------------------- |
| 0      | `CodeSuccess`       | 成功                          |
| 400    | `CodeBadRequest`    | 请求参数错误                  |
| 401    | `CodeUnauthorized`  | 未授权（未登录或 Token 无效） |
| 403    | `CodeForbidden`     | 权限不足                      |
| 404    | `CodeNotFound`      | 资源不存在                    |
| 409    | `CodeConflict`      | 资源冲突                      |
| 500    | `CodeInternalError` | 服务器内部错误                |

### 6.2 基础设施错误码

| 错误码 | 常量名              | 说明       |
| ------ | ------------------- | ---------- |
| 5001   | `CodeDatabaseError` | 数据库错误 |
| 5002   | `CodeRedisError`    | Redis 错误 |

### 6.3 任务相关错误码

| 错误码 | 常量名                    | 说明             |
| ------ | ------------------------- | ---------------- |
| 10001  | `CodeTaskRunning`         | 任务正在运行中   |
| 10002  | `CodeTaskLocked`          | 任务已被锁定     |
| 10003  | `CodeTaskNotFound`        | 任务不存在       |
| 10004  | `CodeExecutorNotFound`    | 执行器不存在     |
| 10005  | `CodeExecutorOffline`     | 执行器离线       |
| 10006  | `CodeExecutorNoCapacity`  | 执行器无可用容量 |
| 10007  | `CodeNoAvailableExecutor` | 无可用执行器     |
| 10008  | `CodeDispatchFailed`      | 任务分发失败     |

### 6.4 用户相关错误码

| 错误码 | 常量名                   | 说明                         |
| ------ | ------------------------ | ---------------------------- |
| 11001  | `CodeUserNotFound`       | 用户不存在                   |
| 11002  | `CodeUserExists`         | 用户已存在                   |
| 11003  | `CodeInvalidCredentials` | 凭证无效（用户名或密码错误） |
| 11004  | `CodeUserInactive`       | 用户已停用                   |
| 11005  | `CodeWrongPassword`      | 密码错误                     |
| 11006  | `CodePasswordWeak`       | 密码强度不足                 |

### 6.5 角色相关错误码

| 错误码 | 常量名                             | 说明                          |
| ------ | ---------------------------------- | ----------------------------- |
| 12001  | `CodeRoleNotFound`                 | 角色不存在                    |
| 12002  | `CodeRoleExists`                   | 角色已存在                    |
| 12003  | `CodeRoleSystemProtected`          | 系统角色受保护，不可删除/修改 |
| 12004  | `CodeCannotDeleteRoleWithChildren` | 角色有子角色引用，不可删除    |

### 6.6 领域相关错误码

| 错误码 | 常量名                   | 说明                     |
| ------ | ------------------------ | ------------------------ |
| 13001  | `CodeDomainNotFound`     | 领域不存在               |
| 13002  | `CodeDomainHasResources` | 领域下仍有资源，无法删除 |
| 13003  | `CodeDomainAccessDenied` | 无权访问该领域           |
| 13004  | `CodeUserDomainNotFound` | 用户领域关联不存在       |

### 6.7 权限相关错误码

| 错误码 | 常量名                         | 说明           |
| ------ | ------------------------------ | -------------- |
| 14001  | `CodePermissionDenied`         | 权限不足       |
| 14002  | `CodeInstancePermissionDenied` | 实例级权限不足 |
| 14003  | `CodePermissionExists`         | 权限已存在     |

### 6.8 API Token 相关错误码

| 错误码 | 常量名                    | 说明              |
| ------ | ------------------------- | ----------------- |
| 15001  | `CodeAPITokenNotFound`    | API Token 不存在  |
| 15002  | `CodeAPITokenInvalid`     | API Token 无效    |

### 6.9 数据源相关错误码

| 错误码 | 常量名                        | 说明             |
| ------ | ----------------------------- | ---------------- |
| 16001  | `CodeDatasourceNotFound`      | 数据源不存在     |
| 16002  | `CodeDatasourceExists`        | 数据源已存在     |
| 16003  | `CodeDatasourceConnectFailed` | 数据源连接失败   |
| 16004  | `CodeDatasourceNameExists`    | 数据源名称已存在 |

### 6.9 查询相关错误码

| 错误码 | 常量名                     | 说明               |
| ------ | -------------------------- | ------------------ |
| 17001  | `CodeQueryError`           | 查询执行错误       |
| 17002  | `CodeConcurrentLimit`      | 并发查询超限       |
| 17003  | `CodeQueryNoDatasource`    | 查询未指定数据源   |
| 17004  | `CodeQueryDisabled`        | 查询功能已禁用     |
| 17005  | `CodeQueryConnectFailed`   | 查询连接失败       |
| 17006  | `CodeQuerySelectOnly`      | 仅允许 SELECT 查询 |
| 17007  | `CodeQueryTimeout`         | 查询超时           |
| 17008  | `CodeQueryHistoryNotFound` | 查询历史不存在     |
| 17009  | `CodeSavedSQLNotFound`     | 保存的SQL不存在    |

### 6.10 接口测试相关错误码

| 错误码 | 常量名                      | 说明             |
| ------ | --------------------------- | ---------------- |
| 18001  | `CodeApiTestNotFound`       | 接口测试不存在   |
| 18002  | `CodeApiTestExecuteFailed`  | 接口测试执行失败 |

---

## 7. 数据库设计

BDopsFlow 使用 rqlite 分布式数据库，所有表名使用 `bdopsflow_` 前缀。

### 7.1 表清单

| 序号 | 表名                             | 说明                   |
| ---- | -------------------------------- | ---------------------- |
| 1    | bdopsflow_domains                | 领域表                 |
| 2    | bdopsflow_users                  | 用户表                 |
| 3    | bdopsflow_tasks                  | 任务表                 |
| 4    | bdopsflow_task_executions        | 任务执行记录表         |
| 5    | bdopsflow_executors              | 执行器节点表           |
| 6    | bdopsflow_task_dependencies      | 任务依赖表（血缘关系） |
| 7    | bdopsflow_task_logs              | 任务执行日志表         |
| 8    | bdopsflow_roles                  | 角色表                 |
| 9    | bdopsflow_permissions            | 权限表                 |
| 10   | bdopsflow_role_permissions       | 角色权限映射表         |
| 11   | bdopsflow_user_roles             | 用户角色映射表         |
| 12   | bdopsflow_user_domains           | 用户领域关联表         |
| 13   | bdopsflow_domain_executors       | 执行器领域分配表       |
| 14   | bdopsflow_datasources            | 数据源表               |
| 15   | bdopsflow_saved_sql              | 保存的SQL表            |
| 16   | bdopsflow_datasource_permissions | 数据源权限表           |
| 17   | bdopsflow_query_history          | 查询历史表             |
| 18   | bdopsflow_system_config          | 系统配置表             |
| 19   | bdopsflow_system_config_history  | 配置变更历史表         |
| 20   | bdopsflow_audit_logs             | 审计日志表             |
| 21   | bdopsflow_webhooks               | Webhook配置表          |
| 22   | bdopsflow_webhook_permissions    | Webhook权限表          |
| 23   | bdopsflow_api_tests              | 接口测试用例表         |
| 24   | bdopsflow_api_test_results       | 接口测试结果表         |
| 25   | bdopsflow_proto_files            | Proto文件表            |
| 26   | bdopsflow_certificates           | 证书文件表             |
| 27   | bdopsflow_api_tokens             | API Token 表           |

### 7.2 基础功能表

#### bdopsflow_domains（领域表）

| 字段        | 类型        | 说明     |
| ----------- | ----------- | -------- |
| id          | INTEGER PK  | 自增主键 |
| name        | TEXT UNIQUE | 领域名称 |
| description | TEXT        | 描述     |
| created_at  | DATETIME    | 创建时间 |
| updated_at  | DATETIME    | 更新时间 |

#### bdopsflow_users（用户表）

| 字段          | 类型        | 说明           |
| ------------- | ----------- | -------------- |
| id            | INTEGER PK  | 自增主键       |
| username      | TEXT UNIQUE | 用户名         |
| real_name     | TEXT        | 真实姓名       |
| phone         | TEXT        | 手机号         |
| password      | TEXT        | 密码（bcrypt） |
| email         | TEXT        | 邮箱           |
| is_active     | BOOLEAN     | 是否激活       |
| last_login_at | DATETIME    | 最后登录时间   |
| created_by    | INTEGER     | 创建人         |
| created_at    | DATETIME    | 创建时间       |
| updated_at    | DATETIME    | 更新时间       |

> 用户与领域的关系通过 `bdopsflow_user_domains` 表管理，用户与角色的关系通过 `bdopsflow_user_roles` 表管理。

#### bdopsflow_user_domains（用户领域关联表）

| 字段       | 类型       | 说明           |
| ---------- | ---------- | -------------- |
| id         | INTEGER PK | 自增主键       |
| user_id    | INTEGER FK | 用户 ID        |
| domain_id  | INTEGER FK | 领域 ID        |
| is_default | BOOLEAN    | 是否为默认领域 |
| created_at | DATETIME   | 创建时间       |

约束：`UNIQUE(user_id, domain_id)`

#### bdopsflow_tasks（任务表）

| 字段                 | 类型       | 说明                   |
| -------------------- | ---------- | ---------------------- |
| id                   | INTEGER PK | 自增主键               |
| name                 | TEXT       | 任务名称               |
| type                 | TEXT       | 任务类型（http/shell） |
| config               | TEXT       | 任务配置（JSON）       |
| cron_expression      | TEXT       | Cron 表达式            |
| timeout_seconds      | INTEGER    | 超时时间，默认 300     |
| retry_count          | INTEGER    | 重试次数，默认 3       |
| retry_interval       | INTEGER    | 重试间隔（秒），默认 5 |
| is_enabled           | BOOLEAN    | 是否启用               |
| status               | TEXT       | 状态，默认 pending     |
| domain_id            | INTEGER FK | 所属领域               |
| webhook_config       | TEXT       | Webhook 配置           |
| webhook_id           | INTEGER FK | Webhook ID             |
| webhook_events       | TEXT       | Webhook 事件，默认 \[] |
| assigned_executor_id | INTEGER FK | 指定执行器             |
| created_by           | INTEGER    | 创建人                 |
| created_at           | DATETIME   | 创建时间               |
| updated_at           | DATETIME   | 更新时间               |

#### bdopsflow_task_executions（任务执行记录表）

| 字段         | 类型        | 说明             |
| ------------ | ----------- | ---------------- |
| id           | INTEGER PK  | 自增主键         |
| task_id      | INTEGER FK  | 任务 ID          |
| execution_id | TEXT UNIQUE | 执行 ID          |
| executor_id  | INTEGER FK  | 执行器 ID        |
| status       | TEXT        | 执行状态         |
| start_time   | DATETIME    | 开始时间         |
| end_time     | DATETIME    | 结束时间         |
| output       | TEXT        | 输出             |
| error        | TEXT        | 错误信息         |
| retry_times  | INTEGER     | 重试次数，默认 0 |
| progress     | INTEGER     | 进度，默认 0     |
| progress_msg | TEXT        | 进度消息         |
| created_at   | DATETIME    | 创建时间         |
| updated_at   | DATETIME    | 更新时间         |

#### bdopsflow_executors（执行器节点表）

| 字段           | 类型        | 说明              |
| -------------- | ----------- | ----------------- |
| id             | INTEGER PK  | 自增主键          |
| name           | TEXT UNIQUE | 执行器名称        |
| address        | TEXT        | 地址              |
| status         | TEXT        | 状态，默认 online |
| last_heartbeat | DATETIME    | 最后心跳时间      |
| capacity       | INTEGER     | 容量，默认 10     |
| current_load   | INTEGER     | 当前负载，默认 0  |
| is_global      | BOOLEAN     | 是否全局，默认 0  |
| created_at     | DATETIME    | 创建时间          |
| updated_at     | DATETIME    | 更新时间          |

#### bdopsflow_task_dependencies（任务依赖表）

| 字段           | 类型       | 说明      |
| -------------- | ---------- | --------- |
| id             | INTEGER PK | 自增主键  |
| task_id        | INTEGER FK | 任务 ID   |
| parent_task_id | INTEGER FK | 父任务 ID |
| created_at     | DATETIME   | 创建时间  |

约束：`UNIQUE(task_id, parent_task_id)`

#### bdopsflow_task_logs（任务执行日志表）

| 字段         | 类型       | 说明                |
| ------------ | ---------- | ------------------- |
| id           | INTEGER PK | 自增主键            |
| execution_id | TEXT       | 执行 ID             |
| task_id      | INTEGER FK | 任务 ID             |
| executor_id  | INTEGER FK | 执行器 ID           |
| node_id      | TEXT       | 节点 ID             |
| log_level    | TEXT       | 日志级别，默认 info |
| message      | TEXT       | 日志消息            |
| log_time     | DATETIME   | 日志时间            |

### 7.3 权限管理表

#### bdopsflow_roles（角色表）

| 字段        | 类型        | 说明                  |
| ----------- | ----------- | --------------------- |
| id          | INTEGER PK  | 自增主键              |
| name        | TEXT        | 角色名称              |
| code        | TEXT UNIQUE | 角色编码              |
| description | TEXT        | 描述                  |
| is_system   | BOOLEAN     | 是否系统角色，默认 0  |
| parent_id   | INTEGER FK  | 父角色 ID（角色继承） |
| domain_id   | INTEGER FK  | 所属领域              |
| created_at  | DATETIME    | 创建时间              |
| updated_at  | DATETIME    | 更新时间              |

#### bdopsflow_permissions（权限表）

| 字段        | 类型       | 说明     |
| ----------- | ---------- | -------- |
| id          | INTEGER PK | 自增主键 |
| resource    | TEXT       | 资源     |
| action      | TEXT       | 操作     |
| description | TEXT       | 描述     |
| created_at  | DATETIME   | 创建时间 |

约束：`UNIQUE(resource, action)`

#### bdopsflow_role_permissions（角色权限映射表）

| 字段          | 类型       | 说明     |
| ------------- | ---------- | -------- |
| id            | INTEGER PK | 自增主键 |
| role_id       | INTEGER FK | 角色 ID  |
| permission_id | INTEGER FK | 权限 ID  |
| created_at    | DATETIME   | 创建时间 |

约束：`UNIQUE(role_id, permission_id)`

#### bdopsflow_user_roles（用户角色映射表）

| 字段       | 类型       | 说明     |
| ---------- | ---------- | -------- |
| id         | INTEGER PK | 自增主键 |
| user_id    | INTEGER FK | 用户 ID  |
| role_id    | INTEGER FK | 角色 ID  |
| domain_id  | INTEGER FK | 领域 ID  |
| created_at | DATETIME   | 创建时间 |

约束：`UNIQUE(user_id, role_id, domain_id)`

#### bdopsflow_domain_executors（执行器领域分配表）

| 字段        | 类型       | 说明      |
| ----------- | ---------- | --------- |
| id          | INTEGER PK | 自增主键  |
| domain_id   | INTEGER FK | 领域 ID   |
| executor_id | INTEGER FK | 执行器 ID |
| assigned_by | INTEGER FK | 分配人    |
| created_at  | DATETIME   | 创建时间  |

约束：`UNIQUE(domain_id, executor_id)`

### 7.4 数据查询表

#### bdopsflow_datasources（数据源表）

| 字段            | 类型       | 说明                    |
| --------------- | ---------- | ----------------------- |
| id              | INTEGER PK | 自增主键                |
| name            | TEXT       | 数据源名称              |
| type            | TEXT       | 数据源类型              |
| host            | TEXT       | 主机地址                |
| port            | INTEGER    | 端口                    |
| path            | TEXT       | 连接路径                |
| database        | TEXT       | 数据库名                |
| username        | TEXT       | 用户名                  |
| password        | TEXT       | 密码（AES加密）         |
| auth_type       | TEXT       | 认证类型，默认 simple   |
| connection_mode | TEXT       | 连接模式，默认 single   |
| zk_hosts        | TEXT       | ZooKeeper 地址          |
| zk_path         | TEXT       | ZooKeeper 路径          |
| rqlite_hosts    | TEXT       | rqlite 集群地址         |
| config          | TEXT       | 额外配置（JSON）        |
| description     | TEXT       | 描述                    |
| domain_id       | INTEGER FK | 所属领域                |
| is_enabled      | BOOLEAN    | 是否启用，默认 1        |
| allow_write_sql | BOOLEAN    | 是否允许写SQL，默认 0   |
| test_status     | TEXT       | 测试状态，默认 untested |
| last_test_at    | DATETIME   | 最后测试时间            |
| created_by      | INTEGER    | 创建人                  |
| updated_by      | INTEGER    | 更新人                  |
| created_at      | DATETIME   | 创建时间                |
| updated_at      | DATETIME   | 更新时间                |

约束：`UNIQUE(name, domain_id)`

#### bdopsflow_saved_sql（保存的SQL表）

| 字段          | 类型       | 说明             |
| ------------- | ---------- | ---------------- |
| id            | INTEGER PK | 自增主键         |
| name          | TEXT       | SQL 名称         |
| datasource_id | INTEGER FK | 数据源 ID        |
| sql_text      | TEXT       | SQL 内容         |
| description   | TEXT       | 描述             |
| created_by    | INTEGER    | 创建人           |
| updated_by    | INTEGER    | 更新人           |
| domain_id     | INTEGER FK | 所属领域         |
| is_public     | BOOLEAN    | 是否公开，默认 0 |
| created_at    | DATETIME   | 创建时间         |
| updated_at    | DATETIME   | 更新时间         |

#### bdopsflow_datasource_permissions（数据源权限表）

| 字段            | 类型       | 说明      |
| --------------- | ---------- | --------- |
| id              | INTEGER PK | 自增主键  |
| datasource_id   | INTEGER FK | 数据源 ID |
| role_id         | INTEGER FK | 角色 ID   |
| user_id         | INTEGER FK | 用户 ID   |
| permission_type | TEXT       | 权限类型  |
| granted_by      | INTEGER    | 授权人    |
| granted_at      | TEXT       | 授权时间  |

约束：`CHECK(role_id IS NOT NULL OR user_id IS NOT NULL)`，`UNIQUE(datasource_id, role_id, permission_type)`，`UNIQUE(datasource_id, user_id, permission_type)`

#### bdopsflow_query_history（查询历史表）

| 字段            | 类型       | 说明           |
| --------------- | ---------- | -------------- |
| id              | INTEGER PK | 自增主键       |
| query_id        | TEXT       | 查询 ID        |
| datasource_id   | INTEGER FK | 数据源 ID      |
| datasource_name | TEXT       | 数据源名称     |
| sql_text        | TEXT       | SQL 内容       |
| database        | TEXT       | 数据库名       |
| execution_time  | REAL       | 执行耗时（秒） |
| row_count       | INTEGER    | 返回行数       |
| status          | TEXT       | 执行状态       |
| error_message   | TEXT       | 错误信息       |
| executed_by     | INTEGER    | 执行人         |
| domain_id       | INTEGER FK | 所属领域       |
| created_at      | DATETIME   | 创建时间       |

#### bdopsflow_system_config（系统配置表）

| 字段         | 类型        | 说明     |
| ------------ | ----------- | -------- |
| id           | INTEGER PK  | 自增主键 |
| config_key   | TEXT UNIQUE | 配置键   |
| config_value | TEXT        | 配置值   |
| description  | TEXT        | 描述     |
| updated_at   | DATETIME    | 更新时间 |

#### bdopsflow_system_config_history（配置变更历史表）

| 字段       | 类型       | 说明     |
| ---------- | ---------- | -------- |
| id         | INTEGER PK | 自增主键 |
| config_key | TEXT       | 配置键   |
| old_value  | TEXT       | 旧值     |
| new_value  | TEXT       | 新值     |
| changed_by | INTEGER FK | 变更人   |
| changed_at | TEXT       | 变更时间 |

### 7.5 审计日志表

#### bdopsflow_audit_logs（审计日志表）

| 字段           | 类型       | 说明        |
| -------------- | ---------- | ----------- |
| id             | INTEGER PK | 自增主键    |
| user_id        | INTEGER    | 操作用户 ID |
| username       | TEXT       | 操作用户名  |
| real_name      | TEXT       | 真实姓名    |
| role           | TEXT       | 用户角色    |
| domain_id      | INTEGER    | 所属领域 ID |
| action         | TEXT       | 操作类型    |
| resource       | TEXT       | 资源类型    |
| resource_id    | TEXT       | 资源 ID     |
| resource_name  | TEXT       | 资源名称    |
| status         | TEXT       | 操作结果    |
| ip_address     | TEXT       | 客户端 IP   |
| user_agent     | TEXT       | 客户端 UA   |
| request_method | TEXT       | HTTP 方法   |
| request_path   | TEXT       | 请求路径    |
| detail         | TEXT       | 操作详情    |
| created_at     | DATETIME   | 操作时间    |

### 7.6 Webhook表

#### bdopsflow_webhooks（Webhook配置表）

| 字段        | 类型       | 说明                 |
| ----------- | ---------- | -------------------- |
| id          | INTEGER PK | 自增主键             |
| name        | TEXT       | Webhook 名称         |
| url         | TEXT       | 回调 URL             |
| method      | TEXT       | HTTP 方法，默认 POST |
| headers     | TEXT       | 请求头，默认 {}      |
| secret      | TEXT       | 签名密钥，默认空     |
| domain_id   | INTEGER FK | 所属领域             |
| is_enabled  | BOOLEAN    | 是否启用，默认 1     |
| description | TEXT       | 描述                 |
| created_by  | INTEGER    | 创建人               |
| created_at  | DATETIME   | 创建时间             |
| updated_at  | DATETIME   | 更新时间             |

约束：`UNIQUE(name, domain_id)`

### 7.8 接口测试表

#### bdopsflow_api_tests（接口测试用例表）

| 字段       | 类型        | 说明                            |
| ---------- | ----------- | ------------------------------- |
| id         | INTEGER PK  | 自增主键                        |
| name       | TEXT        | 测试名称                        |
| type       | TEXT        | 测试类型（http/grpc）           |
| config     | TEXT        | 测试配置（JSON）                |
| created_by | INTEGER FK  | 创建人                          |
| created_at | DATETIME    | 创建时间                        |
| updated_at | DATETIME    | 更新时间                        |

约束：`UNIQUE(name, created_by)`

#### bdopsflow_api_test_results（接口测试结果表）

| 字段             | 类型       | 说明                   |
| ---------------- | ---------- | ---------------------- |
| id               | INTEGER PK | 自增主键               |
| test_id          | INTEGER FK | 测试用例 ID            |
| type             | TEXT       | 测试类型（http/grpc）  |
| status_code      | INTEGER    | HTTP 状态码            |
| latency_ms       | INTEGER    | 响应耗时（毫秒）       |
| headers          | TEXT       | 响应头                 |
| body             | TEXT       | 响应体                 |
| error            | TEXT       | 错误信息               |
| assertions_result| TEXT       | 断言结果（JSON）       |
| executed_by      | INTEGER FK | 执行人                 |
| created_at       | DATETIME   | 创建时间               |

#### bdopsflow_proto_files（Proto文件表）

| 字段          | 类型        | 说明                |
| ------------- | ----------- | ------------------- |
| id            | INTEGER PK  | 自增主键            |
| name          | TEXT        | 文件名称            |
| content       | TEXT        | 文件内容            |
| file_hash     | TEXT        | 文件哈希            |
| parsed_result | TEXT        | 解析结果            |
| dependencies  | TEXT        | 依赖文件 ID（JSON 数组） |
| created_by    | INTEGER FK  | 创建人              |
| created_at    | DATETIME    | 创建时间            |
| updated_at    | DATETIME    | 更新时间            |

约束：`UNIQUE(name, created_by)`

#### bdopsflow_certificates（证书文件表）

| 字段         | 类型        | 说明              |
| ------------ | ----------- | ----------------- |
| id           | INTEGER PK  | 自增主键          |
| name         | TEXT        | 证书名称          |
| ca_cert      | TEXT        | CA 证书           |
| client_cert  | TEXT        | 客户端证书        |
| client_key   | TEXT        | 客户端私钥        |
| created_by   | INTEGER FK  | 创建人            |
| created_at   | DATETIME    | 创建时间          |
| updated_at   | DATETIME    | 更新时间          |

约束：`UNIQUE(name, created_by)`

#### bdopsflow_api_tokens（API Token 表）

| 字段            | 类型        | 说明                                |
| --------------- | ----------- | ----------------------------------- |
| id              | INTEGER PK  | 自增主键                            |
| user_id         | INTEGER FK  | 用户 ID（UNIQUE，每用户仅一个Token） |
| token_encrypted | TEXT        | RSA 加密后的 Token 密文             |
| token_prefix    | TEXT        | Token 前8位（用于展示识别）         |
| last_used_at    | DATETIME    | 最后使用时间                        |
| created_at      | DATETIME    | 创建时间                            |

约束：`UNIQUE(user_id)`，`FOREIGN KEY (user_id) REFERENCES bdopsflow_users(id) ON DELETE CASCADE`

### 7.9 初始化数据

**预设角色**：

| 角色代码     | 名称       | 说明                         |
| ------------ | ---------- | ---------------------------- |
| system_admin | 系统管理员 | 系统最高权限，可管理所有资源 |
| domain_admin | 领域管理员 | 领域级管理权限               |
| user         | 普通用户   | 基础查看和操作权限           |

**默认管理员**：

- 用户名：`admin`
- 密码：`admin123`
- 角色：`system_admin`

**系统配置默认值**：

| 配置键                             | 默认值 | 说明                     |
| ---------------------------------- | ------ | ------------------------ |
| web.enabled                        | false  | 是否启用内置 Web UI      |
| datasource.default_limit           | 1000   | SQL 查询默认限制行数     |
| datasource.max_export_rows         | 1000   | CSV 导出最大行数         |
| datasource.cache_ttl               | 300    | 查询结果缓存 TTL（秒）   |
| datasource.cache_max_size          | 100    | 缓存最大内存占用（MB）   |
| datasource.query_timeout           | 60     | 查询超时时间（秒）       |
| datasource.max_concurrent_per_user | 5      | 单用户并发查询限制       |
| datasource.max_concurrent_global   | 50     | 全局并发查询限制         |
| datasource.allow_write_sql         | false  | 是否允许写操作 SQL       |
| datasource.history_retention_days  | 30     | 查询历史保留天数         |
| datasource.connection_max_idle     | 5      | 连接池最大空闲连接数     |
| datasource.connection_max_open     | 10     | 连接池最大打开连接数     |
| datasource.connection_max_lifetime | 1800   | 连接最大生命周期（秒）   |
| datasource.max_sql_length          | 65536  | SQL 文本最大长度（字节） |
| datasource.max_cell_size           | 65536  | 单个单元格值最大字节数   |
| datasource.health_check_interval   | 300    | 健康检查间隔（秒）       |
| datasource.test_timeout            | 10     | 连接测试超时时间（秒）   |
| api_test.allow_private_network     | false  | 是否允许接口测试访问内网地址 |
| audit_log.retention_days           | 90     | 审计日志保留天数         |

---

## 8. 部署指南

### 8.1 单节点部署

参见 [3. 快速开始](#3-快速开始) 章节。

### 8.2 多节点集群部署

#### 架构概述

- 3 个调度中心节点：通过 Redis 选举主节点，实现故障自动转移
- 3 个 rqlite 节点：通过 Raft 协议保证数据一致性
- Redis Sentinel：Redis 高可用
- 多执行器节点：动态注册和负载均衡

#### 部署 Redis（哨兵模式）

1 主 2 从 + 3 哨兵，确保 Redis 高可用。

#### 部署 rqlite 集群

3 节点 rqlite 集群，使用 `-bootstrap-expect 3` 参数启动。

```bash
docker-compose -f docker-compose-rqlite.yml up -d
sleep 15
curl -XPOST 'http://localhost:4001/db/load?pretty' \
    --data-binary @schema.sql
```

#### 配置调度中心集群

每个节点使用不同的 `node_id`，配置 Sentinel 模式的 Redis 连接，以及多节点 rqlite 地址。

#### 配置执行器集群

执行器支持多调度器地址：

```yaml
scheduler:
  addrs: "scheduler1:50051,scheduler2:50051,scheduler3:50051"
```

#### 部署前端

使用 Nginx 托管前端静态文件，反向代理 API 请求：

```nginx
server {
    listen 80;
    server_name your-domain.com;
    root /opt/bdopsflow/web/dist;
    index index.html;

    location / {
        try_files $uri $uri/ /index.html;
    }

    location /api {
        proxy_pass http://scheduler-cluster:8080;
        proxy_set_header Host $host;
        proxy_set_header X-Real-IP $remote_addr;
        proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
    }
}
```

#### 使用 systemd 管理服务

```ini
[Unit]
Description=BDopsFlow Scheduler
After=network.target

[Service]
Type=simple
User=bdopsflow
WorkingDirectory=/opt/bdopsflow/scheduler
ExecStart=/opt/bdopsflow/scheduler/bin/scheduler
Restart=always
RestartSec=5

[Install]
WantedBy=multi-user.target
```

#### 验证集群

```bash
curl http://node1:8080/health
curl http://node2:8080/health
curl http://node3:8080/health
```

应该只有一个节点返回 `"is_leader": true`。

### 8.3 HTTPS 配置

```nginx
server {
    listen 443 ssl http2;
    server_name your-domain.com;

    ssl_certificate /etc/nginx/ssl/cert.pem;
    ssl_certificate_key /etc/nginx/ssl/key.pem;
    ssl_protocols TLSv1.2 TLSv1.3;
    ssl_ciphers HIGH:!aNULL:!MD5;

    # Security headers
    add_header X-Frame-Options DENY;
    add_header X-Content-Type-Options nosniff;
    add_header X-XSS-Protection "1; mode=block";
    add_header Strict-Transport-Security "max-age=31536000; includeSubDomains" always;

    root /opt/bdopsflow/web/dist;
    index index.html;

    location / {
        try_files $uri $uri/ /index.html;
    }

    location /api {
        proxy_pass http://scheduler-cluster:8080;
        proxy_set_header Host $host;
        proxy_set_header X-Real-IP $remote_addr;
        proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
        proxy_set_header X-Forwarded-Proto $scheme;
    }

    # SSE support
    location /api/logs/stream {
        proxy_pass http://scheduler-cluster:8080;
        proxy_http_version 1.1;
        proxy_set_header Connection '';
        proxy_buffering off;
        proxy_cache off;
        chunked_transfer_encoding off;
    }

    # Gzip compression
    gzip on;
    gzip_types text/plain text/css application/json application/javascript text/xml;
    gzip_min_length 1000;
}
```

### 8.4 Docker 多阶段构建

```dockerfile
# Scheduler
FROM golang:1.24-alpine AS builder
WORKDIR /app
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -o scheduler ./scheduler/cmd

FROM alpine:3.19
RUN adduser -D -g '' bdopsflow
USER bdopsflow
COPY --from=builder /app/scheduler /app/scheduler
COPY --from=builder /app/scheduler/config.yaml.example /app/config.yaml.example
EXPOSE 8080 50051
CMD ["/app/scheduler"]
```

---

## 9. 开发指南

### 9.1 Makefile 快捷命令

#### 编译相关

```bash
make build              # 编译所有组件
make scheduler-build    # 编译调度中心
make executor-build     # 编译执行器
make web-build          # 编译前端
make proto              # 编译 Protobuf
```

#### 运行相关

```bash
make scheduler-run      # 运行调度中心
make executor-run       # 运行执行器
make web-dev            # 运行前端开发服务器
make docker-up          # 使用 Docker 运行完整环境
make docker-down        # 停止 Docker 环境
```

#### 测试相关

```bash
make test               # 运行所有后端测试
make scheduler-test     # 运行调度中心测试
make executor-test      # 运行执行器测试
make web-test           # 运行前端测试
make coverage           # 运行测试并显示覆盖率
```

#### 格式化和清理

```bash
make fmt                # 格式化代码
make clean              # 清理编译产物
```

### 9.2 添加审计日志埋点

1. 在 `routeAuditRules` 中添加精确匹配规则：

```go
var routeAuditRules = map[string]auditRouteRule{
    "/api/new-feature": {Resource: "new_feature", Action: "create"},
}
```

1. 在 `routePrefixRules` 中添加前缀匹配：

```go
var routePrefixRules = []struct {
    Prefix   string
    Resource string
}{
    {"/api/new-feature/", "new_feature"},
}
```

1. 在 Handler 中通过 `c.Set()` 传递业务语义：

```go
c.Set("audit_action", "assign")
c.Set("audit_resource_id", fmt.Sprintf("%d", id))
c.Set("audit_resource_name", name)
c.Set("audit_detail", detail)
```

1. 编写路由解析测试用例

### 9.3 添加新数据源类型

1. 在 `scheduler/internal/datasource/driver/` 中创建新驱动文件，实现 Driver 接口：

```go
type Driver interface {
    Connect() error
    Close() error
    Ping() error
    GetDatabases() ([]string, error)
    GetTables(database string) ([]string, error)
    GetColumns(database, table string) ([]ColumnInfo, error)
    Query(database, sql string, limit int) (*QueryResult, error)
    UseDatabase(database string) error
}
```

1. 在 `datasource/manager.go` 的 `CreateDriver` 方法中注册新类型
2. 在前端 `DatasourceForm.vue` 中添加新类型表单模板
3. 在审计中间件路由规则中添加数据源相关路径
4. 编写驱动单元测试

### 9.4 添加新权限资源

1. 在 `deploy/schema.sql` 的 `bdopsflow_permissions` 表中添加新的 INSERT 记录
2. 在 `permission.go` 模型的 `resourceNameMap` 和 `resourceOrder` 中添加新资源
3. 在前端 `menuPermissionMap.ts` 中添加菜单映射（如需在侧边栏显示）
4. 在路由 `routes.go` 中使用 `RequirePermission(permSvc, resource, action)` 保护新接口
5. 在审计中间件路由规则中添加路由规则
6. 为需要实例级权限的资源，在 `instance_permission.go` 中添加对应逻辑

### 9.5 测试指南

```bash
# 后端测试
cd scheduler && go test -v ./...
cd executor && go test -v ./...

# 测试覆盖率
cd scheduler
go test -coverprofile=coverage.out ./...
go tool cover -html=coverage.out -o coverage.html

# 审计中间件测试
cd scheduler && go test -v ./internal/middleware/ -run TestResolve

# 审计日志服务测试
cd scheduler && go test -v ./internal/service/ -run TestAudit
```

---

## 10. 安全建议

### 10.1 密钥管理

- **JWT 密钥**：生产环境必须修改默认值 `your-secret-key-change-in-production`，使用至少 32 字符的随机字符串
- **数据源加密密钥**：生产环境必须修改默认值 `change-in-prod-32byte-key1-here1`，使用 `key_source: "env"` 从环境变量读取
- **Redis 密码**：生产环境必须设置 Redis 密码
- **RSA 密钥对**：使用 `./scheduler keygen` 生成，不要使用默认密钥

### 10.2 网络安全

- 使用 HTTPS 部署前端和 API
- 配置 `cors_allow_origins` 限制跨域来源
- 使用防火墙限制 Redis 和 rqlite 的访问来源
- gRPC 端口仅对执行器开放

### 10.3 密码安全

- 用户密码使用 bcrypt 加密存储
- 数据源密码使用 AES-256-GCM 加密存储
- SSO 登录密码使用 RSA 公钥加密传输
- 建议开启 `auto_rotate_days` 定期轮换数据源加密密钥

### 10.4 权限最小化

- 遵循最小权限原则分配角色
- 系统管理员账号仅用于系统管理
- 普通用户仅分配必要的权限
- 数据源权限独立控制，避免过度授权

### 10.5 审计日志

- 确保审计日志功能正常开启
- 定期检查审计日志中的异常操作
- 设置合理的日志保留天数（建议 90 天以上）
- 审计日志仅系统管理员可查看

### 10.6 SSO 安全

- SSO 公钥和本地公钥完全独立，互不影响
- SSO 用户本地不存储密码
- SSO 请求设置超时时间，防止服务不可用时长时间阻塞
- SSO 自动创建的用户角色为 `user`，需管理员手动分配权限

### 10.7 数据源安全

- 默认仅允许 SELECT 查询，`allow_write_sql` 需谨慎开启
- 配置合理的查询超时时间和并发限制
- 数据源连接使用只读账号
- 定期检查数据源权限分配

### 10.8 接口测试安全

- 默认禁止访问内网地址（SSRF 防护），`api_test.allow_private_network` 需谨慎开启
- 开启内网访问前评估安全风险，确保仅可信用户拥有接口测试执行权限
- 接口测试数据按用户隔离，用户只能查看和操作自己的测试用例和执行结果
- gRPC mTLS 连接需配置有效的证书

### 10.9 Webhook 安全

- 使用 HTTPS 回调地址
- 配置 `secret` 字段启用 HMAC 签名验证
- 验证回调响应状态码
- 限制 Webhook 回调的目标地址范围

### 10.10 部署安全

- 不要以 root 用户运行服务
- 使用 systemd 管理服务，配置自动重启
- 定期更新依赖版本
- 容器镜像使用非 root 用户
- rqlite 启用 TLS 连接（生产环境）
- Redis 启用密码认证和 TLS

---

## 11. Grafana 图表嵌入

### 11.1 功能概述

BDopsFlow 仪表盘支持嵌入多个 Grafana 图表，无需跳转即可在仪表盘页面查看关键监控。管理员可配置任意数量的 Grafana 图表，支持来自不同 Grafana 实例的图表混合展示。

### 11.2 配置入口

系统管理员登录后，在左侧菜单 **系统管理 → Grafana 图表** 进入管理页面。

### 11.3 新建图表配置

| 字段 | 说明 | 示例 |
|------|------|------|
| 名称 | 图表显示名 | QPS 监控 |
| 描述 | 可选说明 | 网关 QPS 趋势 |
| 嵌入 URL | Grafana 分享链接（必填，必须 http/https） | `https://grafana.example.com/d/abc/xxx?from=now-1h&to=now&kiosk` |
| 宽度 | 网格宽度：1/3、1/2、整行 | 1/2 |
| 高度 | iframe 高度，120-1200 px | 300 |
| 排序号 | 越小越靠前 | 0 |
| 启用 | 是否在仪表盘展示 | 是 |

### 11.4 两种认证模式

**模式一：匿名嵌入（推荐）**

1. 在 Grafana 配置文件 `grafana.ini` 中启用匿名访问和嵌入：
   ```ini
   [auth.anonymous]
   enabled = true
   org_role = Viewer

   [security]
   allow_embedding = true
   ```
2. 在 Grafana 面板点击 **Share → Embed → Embed code**，复制 URL（建议加 `&kiosk` 参数隐藏顶栏）
3. 粘贴到 BDopsFlow 图表配置的"嵌入 URL"字段

**模式二：URL 带 Token 嵌入**

1. 在 Grafana 创建最小权限的只读 Service Account Token
2. 在分享 URL 后追加 `?auth_token=xxx`（或按 Grafana 版本要求的认证参数）
3. 粘贴完整 URL 到 BDopsFlow 配置

> **安全提示**：Token 模式下，完整 URL（含 Token）会通过 iframe 在所有登录用户可见的仪表盘加载。请使用最小权限只读 Token 并定期轮换。BDopsFlow 管理页表格会截断显示 URL（隐藏 query string），但编辑对话框中可见完整 URL。

### 11.5 响应式布局

仪表盘的 Grafana 图表区域使用 3 列网格：
- 桌面端（≥ 992px）：1/3 图表占 1 列，1/2 图表占 2 列，整行图表占满 3 列
- 移动端（≤ 768px）：所有图表单列堆叠

### 11.6 排序管理

在管理页表格中直接编辑"排序号"数字，点击工具栏"保存排序"按钮批量提交。多个图表按 `sort_order` 升序展示。

### 11.7 启停与删除

- **启停**：表格中"状态"列的 `el-switch` 可即时切换，无需进入编辑对话框
- **删除**：点击操作列"删除"按钮，二次确认后硬删除

### 11.8 常见问题

**Q：iframe 显示空白或被拒绝**

Grafana 侧需配置 `allow_embedding = true`。部分 Grafana 版本通过 `X-Frame-Options` 或 CSP 禁止嵌入，需检查 Grafana 的 `[security]` 配置。

**Q：cookie 模式下图表不显示**

Grafana 的 cookie 认证通常无法跨域传递，建议改用 URL Token 方式或匿名嵌入。

**Q：仪表盘未显示 Grafana 区域**

当没有启用的图表时，仪表盘不渲染 Grafana 区域。检查管理页是否有 `enabled=1` 的图表配置。

---

## 相关文档

- [配置指南](./CONFIGURATION.md) - 详细的配置说明和示例
