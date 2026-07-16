# 开发指南

DumpGuard 是 Go 1.22 项目。应保持无 Shell 执行、私有凭证、不可变归档，以及破坏性操作的显式确认。

## 仓库布局

```text
cmd/dumpguard/       CLI and process exit behavior
internal/archive/    archive triplets, verification, listing, pruning
internal/backup/     database selection and backup orchestration
internal/config/     YAML and credential validation
internal/mysql/      official MySQL tool arguments
internal/pitr/       binlog preview and guarded apply
internal/restore/    verified restore and pre-backup protection
internal/runner/     shell-free execution and redaction
tests/integration/   Docker MySQL integration matrix
docs/                English and matching zh-CN documentation
```

保持 package 聚焦于这些所有权边界，并优先使用标准库或项目现有 API。

## 构建与测试目标

安装 Go 1.22 和官方 MySQL 客户端工具，然后运行：

```bash
make build
make test
make integration
make check-docs
make check-repo
make release VERSION=v0.1.0 COMMIT="$(git rev-parse HEAD)" BUILD_DATE="$(date -u +%Y-%m-%dT%H:%M:%SZ)"
```

`make integration` 需要 Docker。产物写入 `bin/`；`make clean` 会删除它们。

## 测试驱动的变更

实现前先编写失败测试，进行最小行为变更，再在测试保持通过时重构。相关场景应覆盖成功、无效输入、取消、清理、权限和保留文件。单元测试不得依赖网络、计时或本地 MySQL 服务端。

```bash
go test ./internal/archive -count=1
go test -race ./... -count=1
go vet ./...
```

Race 和 vet 失败会阻止发布。不要为了通过 CI 而削弱测试或安全检查。

## 集成测试矩阵

Docker 测试会对 MySQL 5.7、8.0 和 8.4 执行真实 backup、verify、restore 和 PITR 流程：

```bash
MYSQL_VERSION=5.7 ./tests/integration/run.sh
MYSQL_VERSION=8.0 ./tests/integration/run.sh
MYSQL_VERSION=8.4 ./tests/integration/run.sh
```

修改 SQL 兼容性、客户端参数、manifest、restore、PITR、凭证、文件系统行为或集成基础设施后，应运行全部版本。绝不要将集成配置指向生产路径。

## 文档检查

英文页面与 `docs/zh-CN/` 页面成对维护。保持标题深度和数量一致，并保持命令、flags、路径、配置 key、JSON 字段和版本字面完全相同。

```bash
make check-docs
```

该检查会拒绝缺失页面、标题数量不匹配、链接损坏和旧占位符。每次用户可见变更都应更新两种语言。

## CI 与发布构建

GitHub Actions 运行 unit、race、vet、repository、macOS 和 Docker matrix 检查。GoReleaser 使用 `CGO_ENABLED=0` 为 Linux 和 macOS 的 amd64、arm64 构建 `dumpguard`，注入元数据，创建 tarball，并发布 `checksums.txt`。

官方产物只能来自匹配 `v*.*.*` 的干净 tag。变更交付流程前，请检查 [.github/workflows](../../.github/workflows) 和 [.goreleaser.yaml](../../.goreleaser.yaml)。

## 贡献与安全

遵循 [CONTRIBUTING.md](../../CONTRIBUTING.md) 和 [Code of Conduct](../../CODE_OF_CONDUCT.md)。保持 commit 范围聚焦，添加 regression test，更新两种语言，并描述操作和安全影响。

按照 [SECURITY.md](../../SECURITY.md) 私下报告漏洞。绝不要提交凭证、生产 manifest、dump、保留 PITR SQL、客户数据或敏感日志。

## 发布流程

1. 确认版本，在 [CHANGELOG.md](../../CHANGELOG.md) 中编写对应的双语章节，并运行 `make check-release-notes VERSION=v0.1.0`。
2. 在干净 worktree 中运行 `go test -race ./...`、`go vet ./...`、`make integration`、`make check-docs` 和 `make check-repo`。
3. 校验 Linux 和 macOS 的 amd64、arm64 构建，并检查 `dumpguard version`。
4. 将已审查变更合并到 `main`，创建 annotated semantic tag，并推送。
5. 监督 [Release workflow](../../.github/workflows/release.yml)，直到发布说明提取和 GoReleaser 均成功。
6. 校验 release notes、四个平台归档、`checksums.txt` 和下载 checksum。
7. 在 [CHANGELOG.md](../../CHANGELOG.md) 中记录例外，并遵循 [SUPPORT.md](../../SUPPORT.md)。
