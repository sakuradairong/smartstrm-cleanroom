# 飞牛影视刷新（部分完成）

已实现任务成功生成后的登录、媒体库匹配、指定目录扫描、独立告警与管理界面。状态保持 **🟡**：HTTPS/TLS 协议 mock 不能证明真实 fnOS 版本兼容，且“移除缺失影片”仍缺少已核对的公开请求契约，**当前没有实现实际清理请求**。

## 公开依据与边界

- [上游插件说明](https://smartstrm.github.io/module/plugins)：任务后刷新、挂载网盘媒体库、自动匹配与指定目录扫描。
- 本仓库 [上游版本说明](UPSTREAM_RELEASE_NOTES.md)：token 过期检测、HTTPS/自签证书、根目录扫描、移除缺失影片的需求；该说明没有公布清理 API 的方法、路径和负载。
- [quark-auto-save 公开 fnv 插件](https://github.com/Cp0204/quark-auto-save/blob/main/plugins/fnv.py)：`/v/api/v1/login`、`/v/api/v1/mdb/list`、`/v/api/v1/mdb/scan/{guid}`、`dir_list`、`Authorization`、`authx` 和业务过期码 `-2`。
- [MoviePilot 公开飞牛客户端](https://github.com/jxxghp/MoviePilot/blob/v2/app/modules/trimemedia/api.py)：上述登录与媒体库目录列表协议的交叉核对。

以上公开文本于 2026-11-29 查阅。实现没有使用闭源 SmartStrm 源码、反编译结果或编译型刷新插件的内部实现。签名算法为公开客户端描述的 MD5 组合，仅用于 fnOS `authx`，不用于本地密码存储或 STRM 签名。未内置供应商密钥；需要签名的服务版本必须由管理员填写 `api_key` 与 `signing_secret`。仅 Token 模式是否可用取决于服务版本的签名要求。

扫描 API 返回 `code=0` 只表示接受了扫描请求，不等于飞牛的异步扫描、刮削或清理已经结束。当前不停止已有飞牛扫描任务，不遇到忙碌错误后退化为整库扫描，也不推测清理接口。`remove_missing=true` 会在扫描提交后产生清晰的“清理协议待验证”告警，`cleanup_requested` 不会被置为 true。真实 fnOS、访问码登录、MFA、异步扫描进度以及版本差异尚未验证。

## 配置

在“配置 → 高级 → 飞牛影视刷新”填写服务地址和凭据，先测试连接，再启用服务与自动刷新。也可以在任务表单的“飞牛影视刷新”中覆盖默认规则；手动刷新按钮位于任务列表。基础 `config.example.json` 继续只包含启动设置，业务配置示例见 [FNOS_REFRESH.example.json](FNOS_REFRESH.example.json)，其中所有启用开关均关闭。

服务配置 `fnos`：

| 字段 | 行为 |
| --- | --- |
| `enabled` | 总开关，默认 false；关闭时不创建客户端、不发出任务刷新请求 |
| `endpoint` | HTTP(S) 服务基地址，例如 `https://nas.example:5667`；不含尾部 `/v`。可含反代基路径，禁止内嵌凭据、Query、Fragment、空主机和非法端口 |
| `force_https` | 发请求前将协议改为 HTTPS，保留显式端口；不会探测 HTTP 或降级回 HTTP |
| `insecure_skip_verify` | 默认 false；只有显式 true 才跳过证书链和主机名校验；界面显示中间人攻击风险提示 |
| `username` / `password` | 登录与过期续签凭据 |
| `token` | 可选初始会话 Token，原样发送于 `Authorization`；运行时续签结果仅存在内存中 |
| `api_key` / `signing_secret` | 可选 `authx` 签名参数，必须成对提供 |
| `timeout_seconds` | 整次操作总超时，0 使用 30 秒，可配置 1–300 秒；等待并发操作、登录、续签和全部扫描共享该期限 |
| `refresh` | 全局默认刷新规则，`enabled` 默认 false |

账号、密码、Token、API Key 和签名密钥在 GET/PUT `/api/config/managed` 与 `/api/config` 中均显示 `********`；空字符串和 `********` 保存均保留已有值。需要清除凭据时应停止服务并在受保护的配置文件中删除对应值；管理 API 的空值不是清除操作。配置仍使用原有 `0600` 原子写入、备份与热更新流程；任务/刷新/工具忙碌时拒绝交接。切换配置会建立新的客户端代际，不继承旧服务的运行时 Token。

刷新规则 `FNOSRefreshConfig`：

- `enabled`：是否在成功生成后自动执行。优先级为 `fnos.refresh` → 全局 `plugins` 中的 `fnos_refresh` → 任务 `plugins` 中的 `fnos_refresh`，后者整体替换规则。任务选择“继承”会移除该任务覆盖。插件形态：`{"type":"fnos_refresh","fnos":{"enabled":true,...}}`。服务凭据只存在于全局服务配置。
- `path_source`：默认 `source`，面向飞牛挂载网盘；`destination` 使用 STRM 输出目录，要求目标 fnOS 版本支持对应媒体。
- `path_mappings`：`[{"from":"/电影","to":"/vol1/media/电影"}]`。按目录边界匹配最长前缀，不能将 `/电影2` 当作 `/电影`；无映射列表使用原路径，有列表但未匹配则整批拒绝。目录必须是规范化的绝对 POSIX 路径，不允许 `..`、反斜杠或控制字符。
- `library_id`：留空根据媒体库 `dir_list` 选择最长包含路径；同长度多个库匹配时拒绝，需显式选择 ID。指定 ID 也必须通过目录归属检查。
- `scan_task_root`、`scan_changed_dirs`：省略均为 true。完整运行和 Webhook 子目录运行都会默认包括任务根目录；后者额外包含本次成功遍历的子目录，增量任务可能重扫未变目录以保守覆盖。不会仅因运行路径是子目录就遗漏根目录。前端显示为“扫描本次遍历的子目录”。
- `directories`：额外扫描目录，使用 `path_source` 选定的任务坐标系，必须在任务根之内，再应用映射。可关闭两个默认扫描范围而只扫描指定目录。
- `remove_missing`：默认 false。当前只有配置、界面和安全告警，实际清理待补公开契约，不应将该选项视为可用清理能力。

最多 256 条映射/指定目录，每次最多 4096 个扫描目录；先验证整批路径及媒体库匹配，再按库发送排序、去重后的 `dir_list`。溢出、无匹配和歧义不会部分提交。网络中途失败可保留已经接受的扫描计数，不自动重复整批扫描。

## 管理 API 与任务安全

| 方法与路径 | 行为 |
| --- | --- |
| `POST /api/fnos/test` | 空对象使用当前配置；`{"config":{...fnos配置...}}` 测试未保存草稿，脱敏/空凭据继承当前值；只登录/查询库数量，不保存、不扫描 |
| `POST /api/tasks/{id}/fnos-refresh` | 使用已应用的任务规则手动刷新，即使自动刷新关闭也可以显式调用；服务总开关必须启用。不执行 STRM 生成、复制或同步删除 |

两者复用 Basic Auth，且在未配置管理员时返回 403；未通过认证返回 401。响应设置 `Cache-Control: no-store`。手动刷新与生成/工具共享任务操作锁并响应请求取消；自动刷新共享任务运行 context，可用“停止”取消。停止已进入刷新的任务仅记录刷新取消告警，已完成的生成仍成功。

自动钩子只在 `Generator.Run` 完整成功（包括原有同步删除安全检查）后执行。生成部分失败、源目录不可读或删除上限阻断均不会调用刷新。刷新失败不会回滚输出、增加生成失败计数、重跑生成或进入删除代码。

历史事件 `fnos_refreshed` / `fnos_refresh_warning` 和任务结果 `fnos_refresh` 包含本地产生的状态、已提交库/目录数量及脱敏错误。日志不包含远端库名、URL、响应正文、reason phrase 或凭据。HTTP 错误只显示数字状态，业务错误只显示数字 `code`。HTTP 401 或业务 `code=-2` 触发重新登录与原请求重试，整个操作最多一次；登录本身不递归重试。仅配置 Token 时会明确提示需要账号密码才能续签。

所有 HTTP 请求禁止重定向，单次响应最多读取 2 MiB + 1 个判定字节并拒绝超限/尾随 JSON；请求总超时、握手/拨号超时和 context 取消均有界。Token 生命周期使用可取消的串行锁，多个任务共享客户端时不会发生登录风暴或数据竞争。

## 改动文件

- 配置：`internal/config/config.go`、`fnos.go`、`fnos_test.go`。
- 客户端与协议测试：`internal/fnos/{client,refresh}.go`、`{client,refresh}_test.go`。
- 任务与历史：`internal/task/{generator,manager,fnos}.go`、`fnos_test.go`、`internal/history/store.go`。
- 管理 API：`internal/app/{app,fnos}.go`、`fnos_test.go`。
- UI：`web/src/api/types.ts`、`components/FNOSResultText.tsx`、`pages/config/FNOSFields.tsx`、`TaskFormModal.tsx`、`pages/{ConfigPage,TasksPage,HistoryPage}.tsx` 及对应单测。
- 文档：本文、示例 JSON、`FEATURE_MATRIX.md`、`EXTERNAL_VALIDATION.md` 与 `README.md`。`UPSTREAM_RELEASE_NOTES.md` 是公开快照，未修改。
- 构建：按项目约定重新生成 `internal/app/ui/dist`（该目录生成物受 `.gitignore` 忽略，源码与生产构建在当前工作区一致）。

## 验证记录

最终验证使用已重建的嵌入资源；Go 命令在仓库根目录执行，npm 命令在 `web/` 执行。

| 命令 | 最终退出码 | 结果 |
| --- | ---: | --- |
| `GOCACHE=/tmp/smartstrm-go-cache go test -race -count=1 ./cmd/... ./internal/...` | 0 | 全部 Go 包通过；新增客户端、配置、任务与 API 协议/竞态覆盖 |
| `GOCACHE=/tmp/smartstrm-go-cache go build -o /tmp/smartstrm-fnos ./cmd/smartstrm` | 0 | 含当前嵌入静态资源的可执行文件 |
| `GOCACHE=/tmp/smartstrm-go-cache go vet ./cmd/... ./internal/...` | 0 | 通过 |
| `npm run test:unit` | 0 | 23 个测试文件、138 项测试通过 |
| `npm run typecheck` | 0 | 通过 |
| `npm run build` | 0 | Vite 构建与 postbuild 完成，更新 `internal/app/ui/dist` |
| `git diff --check` | 0 | 通过 |
| `python3 -m json.tool docs/FNOS_REFRESH.example.json` | 0 | 示例 JSON 合法 |
| `python3 -m json.tool config.example.json` | 0 | 基础配置示例合法且未改变 |

定向验证也全部退出 0：`GOCACHE=/tmp/smartstrm-go-cache go test ./internal/config ./internal/fnos ./internal/task ./internal/app`、`go test -race -count=1 ./internal/fnos`、`go test -race -count=1 ./internal/config ./internal/task`、`go test -race -count=1 ./internal/app`（后三者同样设置该 GOCACHE），以及 `npm run test:unit -- src/pages/config/FNOSFields.test.tsx src/pages/config/TaskFormModal.test.tsx src/pages/HistoryPage.test.tsx src/pages/ConfigAdvanced.test.tsx`（32 项通过）。

过程中的失败如实记录：根目录误执行 npm 两次（一次 typecheck、一次定向 test:unit）均退出 254，改在 `web/` 运行后通过；前端首次全量运行退出 1（137 通过、1 失败），原因是原任务列表刷新按钮的测试选择器与新增飞牛按钮冲突，补充明确的无障碍名称后完整重跑 138 项通过。Go build 输出过只读模块元数据缓存提示，但最终退出 0、可执行文件成功生成；Ant Design 弃用提示和 Vite 大 chunk 提示未导致验证失败。

覆盖包括：可信 CA 的正常 HTTPS、默认拒绝自签/显式允许、强制 HTTPS 不回退到明文、`authx` 请求内容核对、HTTP 401/业务 `-2`、扫描阶段续签、再次过期与登录失败停止、并发共享 Token、等待/请求取消与超时、2 MiB 上限/尾随正文、禁止重定向、恶意上游错误和 GUID 不泄露/不改变路由、最长路径匹配/歧义拒绝/整批预检、根目录/子目录独立开关、源与输出目录映射、子目录运行包含根、生成部分失败/删除上限禁刷新、刷新失败与取消保留 STRM、配置 API 凭据保留/脱敏/热更新、未授权操作零上游请求、前端默认值/风险提示/映射/任务覆盖/手动刷新/历史告警。

隔离协议 mock 不是实际 fnOS 服务证据，本批未进行真机、真实账号、Docker 或浏览器操作验证。
