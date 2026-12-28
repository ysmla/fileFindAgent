# Windows x64 构建与安装

在 Windows 10/11 x64 准备 Go 1.26、Node.js 22.12 或更高版本和 MinGW-w64 的 `windres.exe`，将这些命令加入 PATH。制作安装包还需 NSIS 3 的 `makensis.exe`。在仓库根目录运行以下命令。

```powershell
.\build\windows.ps1 -InstallDependencies -Installer
```

- `-InstallDependencies` 使用锁文件执行 `npm ci`。省略时仅在缺少 `frontend/node_modules` 时安装。每次构建均检查 TypeScript、构建 Vue 静态资源并嵌入程序。
- 只需便携版时省略 `-Installer`。可通过 `-MakeNSIS 'C:\Program Files (x86)\NSIS\makensis.exe'` 指定打包工具，或放在 `build/bin/tools/nsis/Bin/makensis.exe`。
- 产物为 `build/bin/FileFindAgent.exe` 和 `build/bin/FileFindAgent-Setup.exe`。构建脚本不执行代码签名。图标资源已包含在仓库中，修改图标后可运行 `.\build\icons.ps1` 重新生成。

两个版本都检查当前用户和计算机的 Microsoft Edge WebView2 Evergreen Runtime。若缺少运行时，可在[微软下载页](https://developer.microsoft.com/microsoft-edge/webview2/)安装后重试。安装包只为当前用户安装，写入 `%LOCALAPPDATA%\Programs\FileFindAgent`，创建开始菜单与桌面快捷方式。升级或卸载前请从托盘菜单退出。

便携版与安装版共用当前用户的数据目录 `%LOCALAPPDATA%\FileFindAgent`。卸载保留其中的设置、微信凭据和索引。需要解除绑定时请在卸载前使用客户端的微信连接页面。

## 自动构建与发布

推送到 `main` 或在 [Actions → Windows x64](https://github.com/ysmla/fileFindAgent/actions/workflows/windows.yml) 点击 **Run workflow** 可构建测试包。工作流执行前端类型检查、生产构建、NSIS 打包和 `go test ./...`。成功后，在运行详情页的 **Artifacts** 下载 `FileFindAgent-windows-x64`，解压后可得到便携版、安装包和 `SHA256SUMS.txt`。

正式发布由推送版本标签触发。确认目标提交的构建通过，切换到该提交后执行以下命令。示例使用当前版本，标签只能发布一次。

```powershell
git tag -a v0.1.1 -m "FileFindAgent v0.1.1"
git push origin refs/tags/v0.1.1
```

工作流会重新构建并测试，在校验文件摘要后自动创建 [Release](https://github.com/ysmla/fileFindAgent/releases)，生成更新说明并附上三个文件。使用仓库自带的 `GITHUB_TOKEN`，仅发布任务需要 `contents: write`。请勿提前在网页上创建同名 Release。

后续升级时，先在仓库根目录执行 `npm --prefix frontend version 0.1.2 --no-git-tag-version` 更新包版本和锁文件。同步修改 `frontend/src/Management.vue`、`build/app.manifest`、`build/installer.nsi` 和 `build/app.rc` 中的版本号，包括资源文件中的数字版本。提交并推送这些改动，确认构建通过后再推送对应标签，如 `v0.1.2`。
