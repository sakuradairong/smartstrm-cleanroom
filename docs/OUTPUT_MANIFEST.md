# 任务输出清单与自动同步删除上限

实现日期：2026-11-29。对应 [功能矩阵](FEATURE_MATRIX.md) 和 [社区能力研究的推荐架构](research/github-community-capability-review-2026-11-05.md#6-evidence-based-recommendation)。

## 持久化与归属

服务使用配置文件所在数据目录的 `manifests/` 保存清单（默认容器为 `/config/manifests/`）。文件名是任务 ID 与规范化输出目录的 SHA-256，避免任务 ID 造成路径穿越，并隔离不同任务/输出根。改变输出根会使用新的清单，旧目录和旧清单不被自动清除。不提供配置文件路径的内嵌调用使用内存存储；正常 CLI 启动始终有配置文件路径。

每份 JSON 清单包含版本、任务 ID、输出根、更新时间及按输出相对路径索引的条目。每条记录包含 `relative_path`、`storage_id`、`source_path`、`kind`（`strm` / `asset`）、`size`、`sha256` 和 `updated_at`。附属文件摘要在复制时流式计算；验证也流式读取，不将整个附属文件装入内存。

每次生成或复制成功后提交该条记录，增量/子目录运行合并已有条目。清单使用 Linux 无符号链接的目录句柄打开、`0600` 临时文件、文件 fsync、同目录 rename 和目录 fsync；失败或取消的发布保留完整旧版本。发布输出后即使收到停止请求，也用独立、最多 30 秒的 context 完成清单提交；清单提交失败被计为任务失败并禁止同步删除。工具箱内容替换同步更新原本已受管且摘要匹配的条目。

删除必须同时满足任务/输出根绑定、当前源存储和源路径范围，以及实际文件内容摘要与大小匹配。已受管内容的摘要可在签名密钥或 URL 插件改变后继续证明归属，删除无需重新解析远端 File ID。内容被用户改动后保留文件和历史记录，清理预览不把它计为当前可验证受管文件。

尚无清单的老任务在首次运行时，只接管通过原有同源 URL、HMAC、存储与任务源路径校验的 STRM；增量跳过的已验证 STRM 也能接管。迁移不会仅按扩展名接管老字幕/海报等附属文件，它们在被任务实际复制前保持不受管。没有清单时的工具箱预览使用相同签名校验，但预览不会创建清单。已有清单损坏、未来版本、越界路径或符号链接会使操作失败，不回退为扩展名清除。

## 删除计划与阈值

任务配置可选字段：

```json
{
  "sync_delete": true,
  "sync_delete_max_count": 50
}
```

`0` 或省略表示不限制；正整数限制单次自动同步删除的文件数；负数在配置文件、受限配置 API 和运行时预检中拒绝。配置 schema 继续使用 v1。计数包含受管 STRM 与实际复制的附属文件，不包含目录、未受管文件、已修改文件、本轮期望文件和 `keep_local` 保留项。

自动同步删除遵循以下顺序：

1. 扫描和生成；只要任何列表、生成、复制、记录清单等步骤失败，禁止同步删除。子目录覆盖运行也不执行全任务同步删除。
2. 完整遍历输出，验证归属，规划所有待删除文件；规划失败时不执行计划。
3. 若 `上限 > 0 && 计划数 > 上限`，整体中止同步删除，不捕获、不改名、不删除任何输出文件。等于上限允许执行。生成阶段已经成功发布的新增/更新文件会保留。
4. 上限允许时逐项重新打开安全父目录、验证摘要，将文件捕获到私有命名空间，再复验摘要后删除；并更新清单。预览后出现的替换文件会保留，符号链接不会被跟随。沿用既有捕获协议对已打开写句柄/硬链接的约束，见 `internal/pathpolicy/capture_linux.go`。

超限返回 `DeletionCapError`，任务 `result` 包含 `delete_blocked: true`、`delete_planned`、`delete_limit` 和 `removed: 0`，错误文本包含中文原因。结构化日志事件及持久历史事件为 `sync_delete_blocked`，携带相同计数。任务页面、运行日志和仪表盘显示删除保护。上限用于自动同步删除；工具箱清除仍要求独立预览和人工确认。

## API 与工具箱

现有认证规则适用于下列 API：

| API | 结果 |
| --- | --- |
| `GET/PUT /api/config/managed` | 读写、校验任务 `sync_delete_max_count`，基础字段隔离规则不变 |
| `GET /api/tasks/{id}/manifest` | no-store 只读清单；`exists: false` 表示尚未建立；不触发迁移或生成 |
| `GET /api/tasks/{id}/generated` | no-store 清理预览；包含扫描、计划、保留以及 STRM/附属文件受管计数 |
| `DELETE /api/tasks/{id}/generated` | 重新规划并复验受管文件；返回实际删除计数；与任务运行互斥 |
| `GET /api/tasks`、`GET /api/history`、历史 SSE | 结构化删除保护结果/告警 |

清理结果的 `scanned` 是实际检查的 STRM 与有清单记录的附属文件数，`managed_strm` / `managed_assets` 是规划时内容和范围校验通过的计数，`planned` 是符合本次清理条件的文件数。`removed` 是本次已删数量，预览时为 0；`kept` 包含不符合归属条件或执行时已变化的候选文件。未登记的普通媒体和附属文件不属于扫描候选。预览没有锁定文件，执行会重新读取，计数可能改变。

WebUI 高级任务设置提供“自动同步删除上限”，说明 0 不限制及建议设置阈值以防远端空列表误删。工具箱可只读查看输出相对路径、类型、源存储/路径和更新时间；查看清单本身不会启用删除确认。

## 改动文件

| 范围 | 文件 |
| --- | --- |
| 清单存储 | `internal/manifest/store.go`、`internal/manifest/store_test.go` |
| 安全持久化与摘要 | `internal/pathpolicy/files_linux.go`、`files_other.go`、`digest_linux.go`、`digest_other.go`、`digest_linux_test.go` |
| 生成、规划与任务历史 | `internal/task/generator.go`、`outputs.go`、`manager.go`、`tools.go`、`generator_test.go`、`outputs_test.go`、`internal/history/store.go` |
| 配置与 API | `internal/config/config.go`、`config_test.go`、`internal/app/app.go`、`app_test.go`、`outputs_test.go` |
| WebUI 模型与展示 | `web/src/api/types.ts`、`web/src/format.ts`、`web/src/pages/config/TaskFormModal.tsx`、`TaskFormModal.test.tsx`、`web/src/pages/TaskToolsModal.tsx`、`TaskToolsModal.test.tsx`、`TasksPage.tsx`、`TasksPage.test.tsx`、`HistoryPage.tsx`、`HistoryPage.test.tsx`、`DashboardPage.tsx` |
| 文档 | `docs/FEATURE_MATRIX.md`、`docs/OUTPUT_MANIFEST.md` |

## 验证记录

在 Linux 沙箱执行。仓库 `runtime/config` 是现存不可读运行数据，Go 在原工作区展开 `./...` 时会报 `permission denied`，该次退出码为 1；没有改动该目录。将 Git 跟踪文件、未忽略的新源码与构建后的 `internal/app/ui/dist` 复制到 `/tmp/smartstrm-output-validation`，排除运行数据、`.git` 和 `node_modules`，在同源码快照运行精确的全量命令。随后在原工作区对全部代码包再次运行竞态测试。

| 目录 | 命令 | 退出码 / 证据 |
| --- | --- | --- |
| 同源码快照 | `GOCACHE=/tmp/smartstrm-go-cache go test -race ./...` | 0；全部 Go 包通过，包含构建后的嵌入资源 |
| 原工作区 | `GOCACHE=/tmp/smartstrm-go-cache go test -race ./cmd/... ./internal/...` | 0；全部 Go 代码包通过 |
| `web/` | `npm run test:unit` | 0；22 个测试文件、131 项测试通过 |
| `web/` | `npm run typecheck` | 0；TypeScript 无错误 |
| `web/` | `npm run build` | 0；Vite 生产资源输出到 `internal/app/ui/dist`，保留现有大分块提示 |
| 原工作区 | `GOCACHE=/tmp/smartstrm-go-cache go build -o /tmp/smartstrm-output-validation/smartstrm ./cmd/smartstrm` | 0；可执行文件包含生产 WebUI 资源 |
| 原工作区 | `python3 scripts/check_markdown_links.py` | 0；文档相对链接检查通过 |
| 原工作区 | `python3 scripts/check_page_styles.py` | 0；页面样式范围检查通过 |
| 原工作区 | `git diff --check` | 0；无空白错误 |

专门测试覆盖清单原子性、取消保留旧状态、权限、重启、并发发布/读取、路径/符号链接拒绝、旧签名迁移、增量合并、密钥/插件变化、用户修改后保留、STRM/附属文件共同计数、0/等于/超过上限、部分失败禁删、目录替换和文件替换复验。`internal/app/outputs_test.go` 通过 OpenList HTTP 实验服务先生成三个 STRM，再返回成功空列表：阈值 2 时计划 3、实际删除 0，逐字节校验三个既有文件未变，并验证配置 API、认证、清单加载及告警历史跨重启恢复。React 测试覆盖阈值回填/保存、缺省 0、清理分类计数、清单只读展示和删除保护中文提示。

本批没有进行真机、真实云盘账号、真实浏览器或容器运行验证；不将它们作为新增能力的证据。
