# 微信 Send 模块接入与验证

适用 Windows amd64、Go 1.26。需要支持 ClawBot 的微信。协议及恢复策略见 [Send 模块设计](../../docs/SEND_DESIGN.md)。

## 本机联调

在仓库根目录运行，替换为自己的测试目录。第一次建议只放可以外发的样本。**配置模型后，模型可根据取件请求直接发送选中的文件**。

```powershell
go run ./cmd/sendtest -root 'D:\微信取件测试'
```

1. 在本机浏览器打开终端输出的完整链接，保留末尾 `#` 和随机字符串。这个临时密钥只保护本机设置页，切勿分享。
2. 核对授权目录，按需修改单文件上限，默认 100 MiB。点击“获取二维码”，用自己的微信扫码并确认。没有额外的聊天激活指令。若微信要求配对，按页面提示输入手机显示的数字。已有其他机器人绑定时先核对手机提示。
3. 在管理页填入 OpenAI 兼容 API 地址、模型名称和服务所需的密钥，测试工具调用后保存。开启按需读取正文后，模型可获得授权文件的必要文字片段。请先确认服务方可以处理这些内容。
4. 用授权样本验证取件和连续对话。试“把最新的简历发给我，然后告诉我是哪个目录的”，核对附件和目录是否对应。再问“文件多大”，应只收到文字答案。试“只列出论文的 PDF 版本”，等列表返回后再发“发第 2 个”，核对文件是否匹配。所有授权根均不可用时不会自动发送。单个受限子目录不影响其他可读文件的发送。
5. 关闭网页不会停止程序。在原终端按 Ctrl+C 退出。使用相同参数重启会尝试恢复上一次登录和队列。凭据失效时请解除本机绑定再扫码，解除操作会同时清除待处理请求。微信侧绑定需在手机管理。

`sendtest` 是独立联调入口。未配置模型或清除配置后只提示先配置，不搜索或发送附件。授权目录来自必填的 `-root`，大小写应与磁盘一致。消息只发送给扫码登录关联的用户。程序只监听 127.0.0.1 的随机端口，每次启动生成新的页面链接。

默认数据目录是 `%LOCALAPPDATA%\FileFindAgent\send\demo\<授权路径摘要>`。可用 `-data` 更换其父目录。不同授权路径分别保存绑定、设置与队列，防止旧请求在新范围内执行。联调索引单独存入父目录的 `cache\<授权路径摘要>\index-v2`。建议保持同一目录和路径写法。状态库使用 Windows 当前用户的 DPAPI，不能靠复制数据库跨账号迁移。

## 应用接入

```go
// files 是已经配置好范围的 *file.Service。
// agent 是 core.New 返回的实例。
svc, err := send.New(send.Config{Files: files, Run: agent.Run, ShouldMerge: agent.ShouldMerge})
if err != nil { return err }
defer svc.Close(context.Background())
if err := svc.Start(appCtx); err != nil { return err }
// 在此运行窗口及托盘，直至应用退出。最后再关闭 files。
```

- `Start` 非阻塞。未绑定时调用 `Login(ctx, show, pin)`，它会阻塞到绑定结束，应在后台执行。`show` 收到需编码为二维码的内容。`pin` 可为 nil，若实现则需响应 ctx 取消。刷新前取消并等待旧的 Login。退出时同样需要 Core 响应上下文取消。
- `Message.SessionID` 用于 `file.Scope.Session`。同一批消息共用本机接收时间 `Message.ReceivedAt`。Core 用它判断用户回复编号时对应列表是否已经发布。旧版队列缺少该时间时为零值。
- `Run(ctx, msg, out)` 接收本次任务，返回本机状态和错误。正常回复只通过 `out.SendMessage(ctx, text)`、`out.SendFile(ctx, item)` 发送，支持连续调用。路径和候选按用户需求组织成文字，附件只接受本机校验过的文件项。Run 返回后不能继续使用 out。
- 首次发送前调用 `out.Check(ctx)`。它通过 `Config.ShouldMerge` 判断当前请求与相邻消息的关系，传入的 `Message.Followups` 包含已合并的补充。Check 按顺序返回新增补充原文，独立请求保留在队列。若发送返回 `ErrPending`，说明检查后又收到消息，尚未执行外发。应先重新 Check，再由模型确定后续动作。首次交付开始后，新消息留给下一轮。
- Core 从开始处理起限制首次实质反馈时间为 90 秒，通常预留最后 10 秒发送提示。排队不占用该时限，补充条件不重置计时。可选的 `Progress(ctx, text)` 仅尝试一次处理中提示，不阻止后续补充。首次发文件时用 `send.WithResponseDeadline(ctx, deadline, prepareBy)` 限制找到文件提示的提交时间，可选的 `prepareBy` 让上线等待和文件打开提前结束。微信确认后，上传可继续到截止时间之后，仍响应调用方取消。
- 每个发送调用都会同步返回 `Submitted`、`Failed` 或 `Uncertain`。已提交或无法确认的同一文件和同一段文字在当前任务中不会重复外发。`errors.Is(err, send.ErrUploadFailed)` 表明已发出找到文件的提示，但之后传输失败或附件被拒，应说明失败原因。对结果不明的附件先请用户检查微信，不自动重发。正常完成时不会自动追加汇报。
- `SetMaxMiB(n)` 保存正整数上限。修改对下一次文件大小校验生效，不中断正在上传的文件。平台上限可能更低。
- `Status()` 返回连接、大小设置、等待数、当前文件、进度和最近结果。字节数为已交给 HTTP 传输层的明文字节数。最后结果只在内存保留，不包含正文。上传前临时故障最多重试一次，提交状态不明时不会自动补发附件。
- 未指定 `Config.Dir` 时使用 `send.DefaultDir()`，默认位于 File 排除的应用目录内。自定义目录需专用，并在构造 File 时加入 `file.Config.Deny`。新建状态目录授权当前用户及 SYSTEM，已有目录保留原 ACL。

## 测试

```powershell
go build ./...
go vet ./...
go test -count=1 ./...
go test -race -count=1 -cover ./internal/send/... ./cmd/sendtest
go test -run '^$' -bench BenchmarkUpload100MiB -benchtime=1x -benchmem ./internal/send/ilink
```

测试不连微信。集成测试在真实本地卷上校验 File 句柄和文件身份，存储测试调用真实 DPAPI。请在允许创建硬链接和访问卷信息的 Windows 环境中运行。竞态检测需要 C 编译器。100 MiB 基准使用合成输入和模拟 CDN，分配量不代表进程峰值或真实网络耗时。

真实验收时用独立样本，确认扫码、重启后免扫码、断网恢复和连续消息排队。把上限分别设为 99、100 MiB，验证同一份 100 MiB 文件的拒绝与放行。记录传输时间、进程峰值内存和手机能否下载，将手机实际下载的文件另存到电脑，与源文件分别执行 `Get-FileHash -Algorithm SHA256` 并比较。
