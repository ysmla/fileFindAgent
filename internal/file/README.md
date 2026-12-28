# File 模块接入

Windows amd64，Go 1.26。主程序导入 `filefindagent/internal/file`。普通目录模式不需要安装服务。搜索和发送目录必须分别配置，缺少任一项时无远程结果。请使用磁盘上实际的路径大小写，索引根不能相互包含。当前不跟随重解析点，不索引网络共享和离线占位文件。

## Core 和 Send

```go
root := `D:\论文`
svc, err := file.New(file.Config{
    Index:  map[string]string{"papers": root},
    Search: []string{root},
    Send:   []string{root},
    Deny:   []string{filepath.Join(root, "私人")},
})
if err != nil { return err }
defer svc.Close() // 实际应用在退出时调用

scope := file.Scope{Session: sessionID, RootIDs: []string{"papers"}}
result, err := svc.Search(ctx, file.Query{
    Keywords: []string{"多模态", "omni"}, MatchMode: "any",
    Extensions: []string{"pdf", "docx"}, Limit: 20,
}, scope)
if err != nil { return err }
if !result.Complete { return handlePartial(result.Reasons) }
if result.Skipped { reportSkippedLocations() } // 在当前可用范围内继续
if len(result.Items) == 0 { return handleNoMatch() }

// Core 自行排序并保存编号与 Ref 的对应关系。这里演示打开第一项。
selected := result.Items[0]
attachment, err := svc.OpenForSend(ctx, sessionID, selected.Ref)
if err != nil { return err }
defer attachment.Close()
return upload(attachment.Name, attachment.Size, attachment)
```

- 生命周期由应用管理。建库异步进行，`Status()` 返回各卷状态。退出时可用 `CloseContext(ctx)` 限制等待时间，超时后后台清理仍会继续。应用可以再次调用 `Close()` 等待结束。
- 会话标识由绑定逻辑注入。`Scope.RootIDs` 为 nil 时允许配置范围内的所有根，空切片则不授权。查询中的 `root_ids` 只能缩小范围。只向模型序列化查询结果，`Item.Entity` 供本地跨轮去重，禁止传递配置、卷状态或底层错误。
- 文件名和直接父目录分别匹配，每组使用 `all` 或 `any`。时间区间左闭右开，大小上下界都包含，按字节计。排序支持 `relevance`、`modified_desc`、`modified_asc`。默认每页 20 条，最多 100 条。下一页保留原参数，仅更新 `Cursor`。版本改变后重新查询。
- `GetFileInfo(ctx, sessionID, ref)` 校验选中路径。引用只在本进程内有效，默认 15 分钟。收到 `stale_ref` 应重新检索，`denied` 表示无权限，`busy` 可稍后重试。不得改发同实体的其他路径。版本比较使用文件 ID、大小和最后写入时间，无法证明内容完全相同。
- `OpenForSend` 返回的附件支持 `io.ReadSeekCloser`。Send 用同一个只读句柄计算摘要、定位至文件开头并流式上传。持有句柄期间限制写入和删除，传输结束及时关闭。接入方式见 [Send 文档](../send/README.md)。
- `UpdateConfig` 更新范围并重启卷任务。若只需重新扫描某卷，调用 `Rebuild("D:")`。快照默认保存在 `%LOCALAPPDATA%\FileFindAgent\index-v2`。自定义 `CacheDir` 应是应用专用目录，整个目录禁止外发。每分钟检查是否有新版本需要保存，退出时再次保存。普通模式每次启动均复核磁盘。

搜索按本次授权根判断可用范围。普通增量同步期间可以查询上次发布的有效索引。建库、监听溢出后的重建、离线或根目录不可用时，跳过对应范围，不能使用该范围的旧结果。缺失的根目录每秒尝试恢复监听，子目录缺口每 10 秒探测一次，恢复可读后只补扫对应子树。

| 返回值 | 调用方应如何处理 |
| --- | --- |
| `Complete=true, Skipped=false` | 正常检索。空授权仍返回空结果 |
| `Complete=true, Skipped=true` | 已完成可用范围检索。部分目录、磁盘或过期、占用的候选已跳过。可以继续使用经过验证的命中项，零命中时应说明范围受限 |
| `Complete=false` | 所有请求范围均不可用或处理超时，应停止当前取件并提示原因 |

卷状态 `partial` 代表至少一个根可以检索，`unavailable` 代表所有根都有缺口。仅供本机使用的 `Status.IssueCount` 为当前异常目录总数，`Status.Issues` 按路径排序，至多展示 200 条。查询结果的 `Reasons` 仅包含原因代码。不要把异常路径交给模型或微信。

### 一次性管理员补充扫描

当 `Status.CanSupplement` 为真，用户可主动调用 `Service.Supplement(ctx, drive, exchange)`。调用方负责 Windows 提权、身份核验及本机进程通信，助手调用 `ScanSupplement` 返回文件元数据。请求上限 4 MiB，响应上限 256 MiB。仅处理本地固定卷上普通索引根内无法列举的子目录。排除项、敏感路径、重解析点及不可访问的索引根不会作为扫描范围。

补充表只存于当前进程，按原缺口分别维护。`Status.Supplemented` 表示补充的文件元数据条数，普通索引的 `Files` 计数独立。普通权限仍负责逐项搜索校验、正文预览及发送，补扫到元数据不代表普通用户能打开文件。监听到相应子树变更、访问恢复、重建、变更授权或退出后，相关补充表失效。普通索引有缺口时不会写入完整快照，补充表始终不参与磁盘快照。

搜索按批次并发核对候选，整个进程最多同时进行 16 项查询文件校验。权限、原路径、文件版本和敏感硬链接检查仍逐文件执行。发送时会再次校验。由于总数按当前可读的实体计算，高命中率查询的耗时仍与候选数量有关。

### 向绑定用户回复文件路径

用户询问某份文件的位置时，Core 使用已确认候选的 `Ref` 调用 `PathForOwner(ctx, sessionID, ref)`。File 按 `GetFileInfo` 的规则复核会话、有效期、权限、原路径和文件版本，返回该候选的完整本机路径。失败时返回空字符串和错误，不尝试同一文件的其他硬链接。

路径仅用于直接回复绑定用户，不写入 `Item`、模型上下文、工具结果或日志。后续发送附件仍凭 `Ref` 调用 `OpenForSend`。

## 可选 NTFS 服务

`go build -o fileindex.exe ./cmd/fileindex` 生成 Windows SCM 服务程序。需由安装程序配置为 LocalSystem，每个实例绑定一个本机固定卷、一个用户 SID 及一组绝对根目录。服务名为 `FileFindAgent-<instance>`。示例启动参数为 `-instance papers -sid <用户 SID> "D:\论文"`。主进程配置 `Services: map[string]string{"D:": "papers"}`。仓库不自动安装服务、提权或创建 USN 日志。

连接只接受本机指定账户。管道请求只提交日志 ID 和游标。服务使用调用者身份按父目录 ID 打开目录，核对当前目录范围。MFT 名称只用于部分结果，完整版本依赖普通用户的目录核对。USN 按父目录合并。目录变动时先比较直接子目录的文件 ID，仅对新增、移动、替换或不能确定状态的子树做递归复核。客户端同时保留目录监听。服务不可用、日志断档或记录格式不支持时回退普通扫描。

## 验证

在仓库根目录运行。竞态检测需可用的 C 编译器。测试使用临时目录、真实 NTFS 硬链接和本机命名管道，需在允许这些操作的 Windows 环境中执行。

```powershell
go build ./...
go vet ./...
go test -race -count=2 -cover ./...
go test -run '^$' -bench Million -benchtime=100x -benchmem ./internal/file
```

合成基准生成 100 万条文件名，组合词每轮命中 1,000 条。Windows amd64、Ryzen 9 9955HX、Go 1.26.4 的一次 100 轮测试中，建倒排用时 60 ms，压缩列表共 18.01 MiB，候选筛选和子串验证 P95 为 12.6 μs。此项不测磁盘采集、打开文件、权限、排序、总内存或恢复时间。

单元测试通过模拟设备返回值验证 MFT 与 USN 解析和游标边界，使用真实命名管道测试调用者身份与客户端打开权限。另在 Windows 11 的 C、D 两个 NTFS 卷上用临时 LocalSystem 服务实测了目录授权、MFT 枚举、USN 回放、查询与路径对账。普通账户无法遍历的目录不计入对账基准，活跃卷两次扫描之间仍可能发生文件变更。断电、盘符复用和原型日志中的 688 个差异 ID 仍需单独验证。
