# third_party/shellkit

`install.sh` / `package.sh` 使用的 shell 库，来自
<https://github.com/yi-nology/shellkit>，版本见 `shellkit/VERSION`（当前 1.9.0）。

- 许可证：MIT，见 `shellkit/LICENSE`；归属说明见 `shellkit/NOTICE`。
- 只使用 `lib/bootstrap.sh` 与 `lib/core/*`；脚本通过
  `third_party/shellkit/lib/bootstrap.sh` 加载。
- 不放在根目录 `vendor/`，避免 Go 把它当成 Go module vendor 目录。
- 升级：从上游 release 取同版本文件覆盖本目录，再跑
  `make test` 与 `./scripts/install.sh --dry-run`；不要手改库文件。
## third_party/plist.LICENSE

`howett.net/plist v1.0.1` 的 BSD-2-Clause 许可证原文。该库仅用于在 macOS
上只读解析通知中心的二进制 plist（提取登录验证码），不参与网络请求或写盘。
