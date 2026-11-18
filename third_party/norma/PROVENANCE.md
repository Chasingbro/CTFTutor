# third_party/norma — 来源与许可记录

- **上游模块路径**：`github.com/Autumn-27/norma`
- **钉住版本**：`v0.4.3`（本仓库 `go.mod` 以 `replace` 指向本目录）
- **复制日期**：2026-11-18
- **来源**：本机 Go module cache（`GOMODCACHE/github.com/!autumn-27/norma@v0.4.3/`），210 个文件全量复制，含 `examples/`
- **上游仓库状态**：private；其主项目 `github.com/Autumn-27/artex` 已 404，无维护承诺
- **无 LICENSE**：实测 module cache 内只有 `README.md`，无任何 LICENSE/COPYING 文件。无授权即无再分发权
- **处置立场**：本副本仅用于本私有仓库的构建，不对外再分发；不宣称该副本可自由使用。后续如向上游作者取得许可（MIT/Apache/AGPL 任一），再评估公开仓库事宜

## 为什么本地固化而不是 vendor

全量 `go mod vendor` 为 253MB / 3129 文件，会把 40+ 个无关第三方依赖一并搬入仓库。
norma 的 4 个自身依赖（creack/pty、vt10x、x/net、yaml.v3）已在主 `go.mod` 中，
单模块落盘 = 1.7MB / 210 文件，不引入任何新依赖。

## 升级口径

`v0.4.4` 在 goproxy.cn 存在，但本轮目标是「锁死可得性」而非跟进上游。
升级需单独跑 `go test ./agent/...` 全量回归，另行立项。
