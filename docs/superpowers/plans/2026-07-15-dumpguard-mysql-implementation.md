# DumpGuard for MySQL Go 重构实现计划

> **面向 AI 代理的工作者：** 必需子技能：使用 `superpowers:subagent-driven-development`（推荐）或 `superpowers:executing-plans` 逐任务实现此计划。步骤使用复选框（`- [ ]`）语法来跟踪进度。

**目标：** 将现有多个 Bash 脚本重构为可发布的 Go CLI `dumpguard`，提供 MySQL 5.7/8.0/8.4 的逻辑备份、校验、保留清理、全量恢复和 binlog 时间点恢复，并补齐 GitHub 开源项目所需的测试、CI、Release 和治理文件。

**架构：** Go CLI 只编排流程，备份和恢复格式由官方 `mysqldump`、`mysql`、`mysqlbinlog` 生成和消费。配置、外部命令、临时文件、归档、锁和日志分别封装在 `internal` 小模块中；核心服务通过接口接收 runner，单元测试用假的外部命令验证失败路径。旧 Bash 文件从运行路径移除，迁移说明记录不兼容变更。

**技术栈：** Go 1.22、Cobra、YAML v3、跨平台文件锁、Docker Compose、Go test、GoReleaser、GitHub Actions、Apache-2.0。

---

## 文件总览

### 创建

- `go.mod`、`go.sum`：Go 模块与依赖锁定。
- `cmd/dumpguard/main.go`、`cmd/dumpguard/root.go`、`cmd/dumpguard/commands.go`：CLI 入口、版本注入和命令注册。
- `internal/version/version.go`、`internal/version/version_test.go`：构建版本信息。
- `internal/config/config.go`、`internal/config/config_test.go`：YAML 配置、默认值和校验。
- `internal/runner/runner.go`、`internal/runner/runner_test.go`：外部命令执行、超时、退出码和脱敏。
- `internal/mysql/client.go`、`internal/mysql/client_test.go`：MySQL 客户端参数和数据库验证。
- `internal/archive/archive.go`、`internal/archive/archive_test.go`：归档路径、压缩、manifest、SHA-256 和保留清理。
- `internal/lock/lock.go`、`internal/lock/lock_test.go`：跨平台文件锁。
- `internal/logging/logging.go`、`internal/logging/logging_test.go`：文本/JSON 日志和敏感字段过滤。
- `internal/backup/service.go`、`internal/backup/service_test.go`：备份业务流程。
- `internal/restore/service.go`、`internal/restore/service_test.go`：全量恢复业务流程。
- `internal/pitr/service.go`、`internal/pitr/service_test.go`：PITR 预览和应用。
- `tests/fakebin/`：命令级测试用假的 MySQL 工具。
- `tests/integration/docker-compose.yml`、`tests/integration/run.sh`、`tests/integration/fixtures/`：真实 MySQL 集成测试。
- `Makefile`、`.editorconfig`、`.gitattributes`、`.gitignore`：本地开发和仓库规范。
- `LICENSE`、`NOTICE`、`CONTRIBUTING.md`、`CODE_OF_CONDUCT.md`、`SECURITY.md`、`SUPPORT.md`、`CHANGELOG.md`、`MIGRATION.md`：开源治理和迁移文档。
- `README.md`、`README.zh-CN.md`：英文主文档和简体中文文档。
- `.github/workflows/ci.yml`、`.github/workflows/release.yml`、`.github/PULL_REQUEST_TEMPLATE.md`、`.github/ISSUE_TEMPLATE/bug.yml`、`.github/ISSUE_TEMPLATE/feature.yml`、`.github/ISSUE_TEMPLATE/config.yml`：GitHub 自动化和协作模板。
- `.goreleaser.yaml`：跨平台构建、归档、校验和与 Release 配置。

### 删除

- `run_mysql_backup.sh`、`sql_backups.sh`、`sql_restore.sh`、`sql_binlog_restore.sh`、`sql_list_backups.sh`：旧运行入口。
- `scripts/log_rotate.sh`：与备份产品无关且包含硬编码路径的危险脚本。
- `example.config.ini`：由 YAML 示例配置取代。
- `.DS_Store`：从 Git 索引和工作树移除。

### 保留但不纳入运行时

- 旧 Bash 实现只保留在 Git 历史中；不复制到 `legacy/`，避免用户误执行未受支持的安全实现。

---

### 任务 1：建立 Go 模块和版本骨架

**文件：**
- 创建：`go.mod`、`cmd/dumpguard/main.go`、`internal/version/version.go`、`internal/version/version_test.go`、`Makefile`、`.editorconfig`、`.gitattributes`

- [ ] **步骤 1：初始化模块与测试目录**

```bash
go mod init github.com/taotecode/dumpguard-mysql
mkdir -p cmd/dumpguard internal/version
```

- [ ] **步骤 2：编写失败的版本测试**

```go
package version

import "testing"

func TestInfoUsesInjectedBuildValues(t *testing.T) {
	got := Info("v0.1.0", "abc123", "2026-07-15T00:00:00Z")
	if got.Version != "v0.1.0" || got.Commit != "abc123" || got.BuildDate != "2026-07-15T00:00:00Z" {
		t.Fatalf("unexpected version info: %#v", got)
	}
}
```

- [ ] **步骤 3：运行测试确认失败**

运行：`go test ./internal/version`

预期：FAIL，报错 `undefined: Info`。

- [ ] **步骤 4：实现最小版本类型和 CLI 入口**

```go
package version

type BuildInfo struct {
	Version   string
	Commit    string
	BuildDate string
}

func Info(version, commit, buildDate string) BuildInfo {
	return BuildInfo{Version: version, Commit: commit, BuildDate: buildDate}
}
```

`cmd/dumpguard/main.go` 调用 `execute()`，失败时将错误写入 stderr 并返回非零状态；版本变量默认值为 `dev`、`unknown`、`unknown`，由 Release 构建参数覆盖。

- [ ] **步骤 5：运行测试确认通过**

运行：`go test ./internal/version ./cmd/dumpguard`

预期：PASS，当前 CLI 能输出默认版本信息，不连接数据库。

- [ ] **步骤 6：提交**

```bash
git add go.mod go.sum cmd/dumpguard internal/version Makefile .editorconfig .gitattributes
git commit -m "feat(骨架): 初始化 DumpGuard Go 模块"
```

### 任务 2：实现安全配置加载和校验

**文件：**
- 创建：`internal/config/config.go`、`internal/config/config_test.go`、`configs/example.yaml`
- 修改：`go.mod`、`go.sum`

- [ ] **步骤 1：先写配置行为测试**

测试必须覆盖默认值、YAML 解析、缺失密码允许、非法端口、相对归档目录和不安全凭证文件权限：

```go
func TestLoadAppliesDefaultsWithoutPassword(t *testing.T) {
	cfg, err := LoadBytes([]byte("database:\n  host: db\n  user: backup\n"))
	if err != nil { t.Fatal(err) }
	if cfg.Database.Port != 3306 || cfg.Backup.RetentionDays != 365 || cfg.Database.Password != "" {
		t.Fatalf("unexpected defaults: %#v", cfg)
	}
}

func TestValidateRejectsWorldReadableCredentialFile(t *testing.T) {
	cfg := Config{Database: Database{CredentialFile: "/tmp/client.cnf"}, Backup: Backup{Root: "/tmp/backups"}}
	if err := Validate(cfg, func(string) (uint32, error) { return 0644, nil }); err == nil {
		t.Fatal("expected credential permission error")
	}
}
```

- [ ] **步骤 2：运行配置测试确认失败**

运行：`go test ./internal/config`

预期：FAIL，报错 `undefined: LoadBytes` 或 `undefined: Config`。

- [ ] **步骤 3：实现配置类型和校验**

定义 `Config`、`Database`、`Credentials`、`Backup`、`Restore`、`PITR`、`Commands`、`Logging` 类型；`LoadBytes` 使用 `yaml.v3`，`Validate` 检查：主机非空、端口为 1-65535、归档根目录为绝对路径、保留天数不小于 0、外部命令非空、凭证文件模式不允许 group/world write。密码字段不出现在类型定义中。

示例配置包含 `database.host/user/port/name`、`credentials.file`、`backup.root/retention_days`、`restore.create_pre_backup`、`pitr.binlog_dir`、`commands.*` 和 `logging.level`。

- [ ] **步骤 4：运行配置测试确认通过**

运行：`go test ./internal/config -v`

预期：所有配置测试 PASS。

- [ ] **步骤 5：提交**

```bash
git add go.mod go.sum internal/config configs/example.yaml
git commit -m "feat(配置): 添加 YAML 配置与凭证权限校验"
```

### 任务 3：实现外部命令执行器和日志脱敏

**文件：**
- 创建：`internal/runner/runner.go`、`internal/runner/runner_test.go`、`internal/logging/logging.go`、`internal/logging/logging_test.go`、`internal/testutil/fake_runner.go`

- [ ] **步骤 1：编写命令执行和脱敏失败测试**

```go
func TestRunnerReturnsExitCodeAndStderr(t *testing.T) {
	r := New()
	result, err := r.Run(context.Background(), Command{Name: "sh", Args: []string{"-c", "echo boom >&2; exit 7"}})
	if err == nil || result.ExitCode != 7 || !strings.Contains(result.Stderr, "boom") {
		t.Fatalf("unexpected result: %#v, %v", result, err)
	}
}

func TestRedactHidesPasswordAndCredentialPath(t *testing.T) {
	got := Redact([]string{"mysql", "--password=secret", "--defaults-extra-file=/tmp/client.cnf"})
	joined := strings.Join(got, " ")
	if strings.Contains(joined, "secret") || strings.Contains(joined, "client.cnf") {
		t.Fatalf("sensitive data leaked: %s", joined)
	}
}
```

- [ ] **步骤 2：运行测试确认失败**

运行：`go test ./internal/runner ./internal/logging`

预期：FAIL，报错 `undefined: New` 或 `undefined: Redact`。

- [ ] **步骤 3：实现最小 runner**

定义 `Command{Name string; Args []string; Env []string; Dir string}`、`Result{Stdout, Stderr string; ExitCode int; Duration time.Duration}` 和 `Runner.Run(ctx, command)`；使用 `exec.CommandContext`，只记录脱敏后的命令，遇到 `context.DeadlineExceeded` 返回可识别的超时错误。`Redact` 将 `--password=*`、`MYSQL_PWD` 和凭证文件路径替换为固定占位符。

同时在 `internal/testutil/fake_runner.go` 定义 `FakeRunner`，提供 `Run`、`Called(name string) bool` 和可配置的 stdout、stderr、exit code、错误值，供备份、恢复和 PITR 测试复用。

- [ ] **步骤 4：运行测试确认通过**

运行：`go test ./internal/runner ./internal/logging -v`

预期：所有测试 PASS，并且测试输出不包含 `secret`。

- [ ] **步骤 5：提交**

```bash
git add internal/runner internal/logging
git commit -m "feat(执行器): 增加超时控制与凭证脱敏"
```

### 任务 4：实现文件锁和归档产物

**文件：**
- 创建：`internal/lock/lock.go`、`internal/lock/lock_test.go`、`internal/archive/archive.go`、`internal/archive/archive_test.go`
- 修改：`go.mod`、`go.sum`

- [ ] **步骤 1：编写路径、manifest、校验和和锁测试**

```go
func TestArchivePathUsesDatabaseAndDate(t *testing.T) {
	got := Path("/var/backups", "app", time.Date(2026, 7, 15, 12, 30, 0, 0, time.UTC))
	want := "/var/backups/app/2026/07/15/20260715T123000Z-app.sql.gz"
	if got != want { t.Fatalf("got %q want %q", got, want) }
}

func TestFinalizeWritesChecksumAndManifestAtomically(t *testing.T) {
	dir := t.TempDir()
	result, err := Finalize(dir, "app", bytes.NewBufferString("SELECT 1;\n"), Manifest{Database: "app"}, time.Date(2026, 7, 15, 0, 0, 0, 0, time.UTC))
	if err != nil { t.Fatal(err) }
	for _, path := range []string{result.Archive, result.Checksum, result.Manifest} {
		if _, err := os.Stat(path); err != nil { t.Fatalf("missing %s: %v", path, err) }
	}
}

func TestLockRejectsSecondHolder(t *testing.T) {
	path := filepath.Join(t.TempDir(), "backup.lock")
	one, err := Acquire(path); if err != nil { t.Fatal(err) }
	defer one.Release()
	if _, err := Acquire(path); !errors.Is(err, ErrLocked) { t.Fatalf("got %v", err) }
}
```

- [ ] **步骤 2：运行测试确认失败**

运行：`go test ./internal/archive ./internal/lock`

预期：FAIL，报错缺少 `Path`、`Finalize` 或 `Acquire`。

- [ ] **步骤 3：实现归档和锁**

`archive` 使用 `gzip.Writer` 写入临时 `.part` 文件，完成后计算 SHA-256，写入一行校验文件和 JSON manifest，再用 `os.Rename` 原子移动；`List` 只返回三件产物齐全且校验通过的条目；`Prune` 使用文件时间和 manifest 时间删除超过保留天数的完整归档。提供 `archive.New()` 工厂返回归档服务。`lock` 使用 `gofrs/flock`，锁被占用时返回 `ErrLocked`，进程退出和信号处理由服务层释放；提供 `lock.Noop()` 供不需要锁的单元测试使用。

- [ ] **步骤 4：运行测试确认通过**

运行：`go test ./internal/archive ./internal/lock -v`

预期：所有测试 PASS；再次运行不会留下 `.part` 文件。

- [ ] **步骤 5：提交**

```bash
git add go.mod go.sum internal/archive internal/lock
git commit -m "feat(归档): 添加原子写入、校验和与并发锁"
```

### 任务 5：实现 MySQL 客户端适配层

**文件：**
- 创建：`internal/mysql/client.go`、`internal/mysql/client_test.go`

- [ ] **步骤 1：编写客户端参数测试**

```go
func TestDumpArgsNeverContainPassword(t *testing.T) {
	c := Client{DumpCommand: "mysqldump", CredentialFile: "/run/secrets/mysql.cnf"}
	args := c.DumpArgs(Database{Host: "db", Port: 3306, User: "backup", Name: "app"})
	joined := strings.Join(args, " ")
	if strings.Contains(joined, "password") || strings.Contains(joined, "secret") {
		t.Fatalf("password leaked: %s", joined)
	}
	if !strings.Contains(joined, "--defaults-extra-file=/run/secrets/mysql.cnf") { t.Fatal(joined) }
}

func TestValidateIdentifierRejectsSQLFragment(t *testing.T) {
	if err := ValidateIdentifier("app; DROP DATABASE app"); err == nil { t.Fatal("expected rejection") }
}
```

- [ ] **步骤 2：运行测试确认失败**

运行：`go test ./internal/mysql`

预期：FAIL，报错缺少 `Client` 或 `ValidateIdentifier`。

- [ ] **步骤 3：实现客户端**

定义 `Client`、`Database`、`DumpArgs`、`MysqlArgs`、`BinlogArgs` 和 `ValidateIdentifier`。所有数据库连接命令附带 `--defaults-extra-file`，备份参数使用 `--single-transaction`、`--routines`、`--events`、`--triggers`、`--hex-blob` 和兼容 MySQL 5.7/8.0/8.4 的 `--master-data=2`；数据库名只通过参数传递，SQL 标识符只由校验后的值生成。提供 `Ping`、`ServerVersion` 和 `VerifyDatabase` 方法。

- [ ] **步骤 4：运行测试确认通过**

运行：`go test ./internal/mysql -v`

预期：所有测试 PASS，测试命令参数不含明文密码。

- [ ] **步骤 5：提交**

```bash
git add internal/mysql
git commit -m "feat(MySQL): 封装客户端命令与标识符校验"
```

### 任务 6：实现备份、列表和校验服务

**文件：**
- 创建：`internal/backup/service.go`、`internal/backup/service_test.go`

- [ ] **步骤 1：编写备份行为失败测试**

```go
func TestBackupDoesNotPublishWhenDumpFails(t *testing.T) {
	root := t.TempDir()
	runner := testutil.FakeRunner{Err: errors.New("mysqldump failed")}
	svc := NewService(runner, archive.New(), lock.Noop())
	if _, err := svc.Backup(context.Background(), Request{Root: root, Database: "app"}); err == nil { t.Fatal("expected failure") }
	entries, _ := os.ReadDir(root)
	if len(entries) != 0 { t.Fatalf("published partial backup: %v", entries) }
}

func TestListMarksChecksumMismatch(t *testing.T) {
	item := Item{Archive: "/tmp/app.sql.gz", ChecksumValid: false}
	if item.Status() != "invalid" { t.Fatalf("got %s", item.Status()) }
}
```

- [ ] **步骤 2：运行测试确认失败**

运行：`go test ./internal/backup`

预期：FAIL，报错缺少 `NewService` 或 `Request`。

- [ ] **步骤 3：实现备份服务**

`Service.Backup` 加载数据库列表，获取锁，调用 `mysql.Client.DumpArgs`，把 stdout 流式写入 `archive.Finalize`，失败时删除临时目录并不发布任何最终产物；成功后执行 `List`、校验和检查和 `Prune`。`Service.List` 支持按数据库过滤、按时间倒序和状态筛选；`Service.Verify` 只读取归档，不访问数据库。测试文件通过 `testutil.FakeRunner` 注入命令行为。

- [ ] **步骤 4：运行测试确认通过**

运行：`go test ./internal/backup -v`

预期：所有测试 PASS，失败备份不会留下最终归档。

- [ ] **步骤 5：提交**

```bash
git add internal/backup
git commit -m "feat(备份): 添加备份、列表与校验服务"
```

### 任务 7：实现全量恢复服务

**文件：**
- 创建：`internal/restore/service.go`、`internal/restore/service_test.go`

- [ ] **步骤 1：编写恢复保护测试**

```go
func TestRestoreStopsWhenPreRestoreBackupFails(t *testing.T) {
	runner := testutil.FakeRunner{FailOn: "mysqldump"}
	svc := NewService(runner, archive.New())
	err := svc.Restore(context.Background(), Request{Archive: "backup.sql.gz", Database: "app", CreatePreBackup: true})
	if err == nil || !errors.Is(err, ErrPreRestoreBackup) { t.Fatalf("got %v", err) }
	if runner.called("mysql") { t.Fatal("restore executed after pre-backup failure") }
}

func TestRestoreVerifiesChecksumBeforeImport(t *testing.T) {
	runner := testutil.FakeRunner{}
	svc := NewService(runner, archive.New())
	err := svc.Restore(context.Background(), Request{Archive: "invalid.sql.gz", Database: "app"})
	if !errors.Is(err, archive.ErrChecksumMismatch) { t.Fatalf("got %v", err) }
	if runner.called("mysql") { t.Fatal("mysql should not run") }
}
```

- [ ] **步骤 2：运行测试确认失败**

运行：`go test ./internal/restore`

预期：FAIL，报错缺少 `ErrPreRestoreBackup` 或 `Restore`。

- [ ] **步骤 3：实现恢复流程**

`Service.Restore` 依次验证归档、解压到 `os.MkdirTemp`、可选执行一次保护性 `mysqldump`、调用 `mysql` 导入、执行数据库/表/记录验证，然后清理临时目录。保护性备份失败、校验和错误、解压错误和导入错误分别返回可判断的错误类型；错误时保留 SQL 路径并禁止后续阶段执行。恢复服务不读取标准输入，确认由 CLI 层完成；归档校验和错误统一复用 `archive.ErrChecksumMismatch`。

- [ ] **步骤 4：运行测试确认通过**

运行：`go test ./internal/restore -v`

预期：所有测试 PASS，保护性备份失败时 `mysql` 调用次数为 0。

- [ ] **步骤 5：提交**

```bash
git add internal/restore
git commit -m "feat(恢复): 添加校验、保护性备份与验证流程"
```

### 任务 8：实现 PITR preview/apply

**文件：**
- 创建：`internal/pitr/service.go`、`internal/pitr/snapshot.go`、`internal/pitr/service_test.go`
- 修改：`internal/mysql/client.go`、`internal/mysql/client_test.go`

- [ ] **步骤 1：编写 PITR 失败测试**

```go
func TestValidateWindowRejectsReversedTime(t *testing.T) {
	if err := ValidateWindow("2026-07-15T10:00:00Z", "2026-07-15T09:00:00Z"); err == nil { t.Fatal("expected reversed window error") }
}

func TestPreviewAndApplyUseSameSQLFile(t *testing.T) {
	runner := &testutil.FakeRunner{}
	svc := NewService(runner, func() (string, error) { return t.TempDir(), nil })
	svc.Client.CredentialFile = "/secure/client.cnf"
	preview, err := svc.Preview(context.Background(), Request{
		Database: mysql.Database{Host: "db.internal", Port: 3306, User: "backup", Name: "app"},
		BackupRoot: backupRoot, From: "2026-07-15T09:00:00Z", To: "2026-07-15T10:00:00Z", BinlogDir: binlogDir,
	})
	if err != nil { t.Fatal(err) }
	apply, err := svc.Apply(context.Background(), Request{
		Database: mysql.Database{Host: "db.internal", Port: 3306, User: "backup", Name: "app"},
		SQLFile: preview.SQLFile, ExpectedSQLSHA256: preview.SQLSHA256,
	})
	if err != nil { t.Fatal(err) }
	if preview.SQLSHA256 != apply.SQLSHA256 { t.Fatalf("preview/apply differ: %s %s", preview.SQLSHA256, apply.SQLSHA256) }
}
```

- [ ] **步骤 2：运行测试确认失败**

运行：`go test ./internal/pitr`

预期：FAIL，报错缺少 `ValidateWindow` 或 `Preview`。

- [ ] **步骤 3：实现 PITR 服务**

定义：

```go
type Request struct {
	Database          mysql.Database
	BackupRoot        string
	From              string
	To                string
	BinlogDir         string
	SQLFile           string
	ExpectedSQLSHA256 string
}

type Result struct {
	SQLFile      string
	SQLSHA256    string
	Lines        int64
	Transactions int64
}

type TempDirFactory func() (string, error)
```

`NewService` 接收 runner 和 `TempDirFactory`，并持有可注入的 `*mysql.Client` 与
`*archive.Service`。实现要求：

- `Preview` 严格解析带时区、秒精度的 RFC3339 起止时间，按 instant 比较后转换成 UTC
  `YYYY-MM-DD HH:MM:SS`，并让 `mysqlbinlog` 在 `TZ=UTC` 下执行。
- 从 `BackupRoot` 选择不晚于 `From` 的最近一次校验通过的 manifest；选中的 manifest
  坐标缺失、起点文件缺失或文件序号断档必须失败，不得静默回退到更旧备份；`v0.1.0`
  不实现 GTID 过滤。
- canonicalize 本地 `BinlogDir`，只接受与 manifest 起点同前缀、数字后缀连续的非
  symlink 常规文件并按数字顺序传参，不使用远程读取参数。
- 扩展 `mysql.Client.BinlogArgs` 接收首文件 position，使用
  `--start-position --start-datetime --stop-datetime --database
  --base64-output=AUTO --verbose -- <files...>`。`AUTO` 保留 ROW binlog 的可重放
  `BINLOG` 载荷；禁止使用只适合阅读、不可执行的 `DECODE-ROWS` 产物。
- `Preview` 在 `0700` 隔离目录创建 `0600` SQL，流式写入并统计物理行数与提交事务
  边界，不使用有 token 上限的 Scanner；成功或命令失败/取消均保留完整或部分 SQL，
  错误通过结构化 Failure 暴露阶段和路径。
- `mysqlbinlog` 与 `mysql` 子进程环境必须移除 `MYSQL_PWD`、`DUMPGUARD_DB_PASSWORD`
  等密码变量；凭证只通过已校验的 option file 传递，`TZ=UTC` 不得重新引入敏感环境。
- `Apply` 必须要求 64 位十六进制 `ExpectedSQLSHA256`；对原 SQL 执行
  `Lstat -> Open -> Fstat/SameFile`，拒绝 symlink/FIFO/目录及非私有权限。随后把原 SQL
  流式复制到独立 `0700` 目录的 `0600` 私有快照并同时计算 SHA/摘要；摘要不匹配时零
  MySQL。摘要一致后 seek 快照 FD 到起点、删除快照路径，再把同一快照 FD 作为 `mysql`
  stdin，任何结果都清理快照目录。成功后重新校验原 SQL 的 identity 和 SHA，避免返回
  已被替换或原地改写的路径。
- 两者不做表名 grep，不执行 Shell，不远程拉取 binlog。事务完整性由官方
  `mysqlbinlog` 原样输出和任务 10 的真实 ROW binlog 集成测试证明，不自研解析器。

必测边界包括：无效/无时区/小数秒/相等或逆序时间，不同 offset 的同一 instant，
manifest 选择与空坐标，binlog 数字排序/断档/symlink/FIFO，超长 SQL 行与无末尾换行，
preview 失败留存，apply 缺失/非法/不匹配 SHA 时零 MySQL，路径身份替换、同 inode 原地
改写、快照 unlink/清理失败、context 取消、凭证不进入输出或错误。

- [ ] **步骤 4：运行测试确认通过**

运行：`go test ./internal/pitr -v`

预期：所有测试 PASS，preview 和 apply 的 SHA-256 相同。

- [ ] **步骤 5：提交**

```bash
git add internal/pitr
git commit -m "feat(PITR): 添加 binlog 预览与时间点恢复"
```

### 任务 9：接入 Cobra CLI 和稳定输出

**文件：**
- 创建：`cmd/dumpguard/root.go`、`cmd/dumpguard/commands.go`、`cmd/dumpguard/commands_test.go`
- 修改：`cmd/dumpguard/main.go`、`internal/version/version.go`、`go.mod`、`go.sum`

- [ ] **步骤 1：编写命令行失败测试**

```go
func TestRootRegistersPublicCommands(t *testing.T) {
	root := NewRoot(Config{Out: io.Discard, Err: io.Discard})
	for _, name := range []string{"config", "backup", "list", "verify", "restore", "pitr", "version"} {
		if root.CommandPath(name) == "" { t.Fatalf("missing command %s", name) }
	}
}

func TestRestoreRequiresYesInNonInteractiveMode(t *testing.T) {
	cmd := NewRoot(Config{Out: io.Discard, Err: io.Discard})
	cmd.SetArgs([]string{"restore", "--config", "config.yaml", "--backup", "x"})
	if err := cmd.Execute(); !errors.Is(err, ErrConfirmationRequired) { t.Fatalf("got %v", err) }
}
```

- [ ] **步骤 2：运行测试确认失败**

运行：`go test ./cmd/dumpguard`

预期：FAIL，报错缺少 `NewRoot` 或公开命令。

- [ ] **步骤 3：实现命令注册**

使用 Cobra 注册 `config init`、`backup`、`list`、`verify`、`restore`、`pitr preview`、`pitr apply` 和 `version`。每个命令读取全局配置、创建服务依赖、将结构化结果输出为文本或 JSON；`restore` 与 `pitr apply` 在无 `--yes` 时返回 `ErrConfirmationRequired`。命令层只负责参数、确认和输出，业务错误由服务层返回。

- [ ] **步骤 4：运行 CLI 测试确认通过**

运行：`go test ./cmd/dumpguard -v` 和 `go run ./cmd/dumpguard version`

预期：测试 PASS，命令输出包含 `dumpguard`、版本、commit 和构建日期。

- [ ] **步骤 5：提交**

```bash
git add go.mod go.sum cmd/dumpguard internal/version
git commit -m "feat(CLI): 添加统一命令与 JSON 输出"
```

### 任务 10：添加 Docker MySQL 集成测试

**文件：**
- 创建：`tests/integration/docker-compose.yml`、`tests/integration/run.sh`、`tests/integration/fixtures/schema.sql`、`tests/integration/fixtures/seed.sql`
- 修改：`Makefile`

- [ ] **步骤 1：编写测试夹具和 Compose 服务**

`schema.sql` 创建 `app.items`，`seed.sql` 插入可验证记录；Compose 定义环境变量 `MYSQL_VERSION`、固定测试密码、`binlog_format=ROW` 和 `log_bin`，服务健康检查使用 `mysqladmin ping`。

- [ ] **步骤 2：先运行集成脚本确认 CLI 尚未满足验收**

运行：`MYSQL_VERSION=8.0 ./tests/integration/run.sh`

预期：在备份、恢复或 PITR 阶段失败，脚本返回非零并指出未实现的验收步骤。

- [ ] **步骤 3：实现集成流程**

脚本等待健康检查后：初始化第一批数据并执行 `dumpguard backup`，随后插入第二批数据、
刷新 binlog 并记录目标时间；再删除并重建数据库、执行 `dumpguard restore --yes` 验证只含
第一批数据，最后对备份时间到目标时间执行 `pitr preview`，把其 SQL 路径与 SHA-256
传给 `pitr apply --yes`，验证两批记录数和内容。每个阶段失败都打印容器日志并执行
`docker compose down -v`。

- [ ] **步骤 4：运行三版本集成测试**

运行：`for version in 5.7 8.0 8.4; do MYSQL_VERSION="$version" ./tests/integration/run.sh; done`

预期：三次均输出 `integration tests passed` 并返回 0。

- [ ] **步骤 5：提交**

```bash
git add tests/integration Makefile
git commit -m "test(集成): 添加 MySQL 5.7 到 8.4 恢复矩阵"
```

### 任务 11：补齐开源文档和迁移说明

**文件：**
- 创建：`LICENSE`、`NOTICE`、`CONTRIBUTING.md`、`CODE_OF_CONDUCT.md`、`SECURITY.md`、`SUPPORT.md`、`CHANGELOG.md`、`MIGRATION.md`、`README.md`、`README.zh-CN.md`

- [ ] **步骤 1：写文档验收脚本**

在 `Makefile` 增加 `check-docs` 目标，验证上述文件存在、README 不包含 `yourusername`、`your_password`、`config.ini` 运行指令和未经证实的 Docker “已测试”声明。

- [ ] **步骤 2：运行文档检查确认失败**

运行：`make check-docs`

预期：FAIL，因为新文档文件尚未全部创建，且旧 README 仍存在占位 URL。

- [ ] **步骤 3：实现文档**

英文 README 作为 GitHub 主入口，包含徽章、快速安装、`dumpguard config init`、备份/验证/恢复/PITR 示例、密码安全、兼容性矩阵、灾难恢复警告、故障排查、贡献/安全/许可证链接和 MySQL 商标声明。`README.zh-CN.md` 保持同一命令契约。`MIGRATION.md` 明确旧 Bash 命令到新 CLI 的不兼容映射。`SECURITY.md` 指向私下漏洞报告，不要求公开 Issue。

- [ ] **步骤 4：运行文档检查确认通过**

运行：`make check-docs`

预期：输出 `documentation checks passed` 并返回 0。

- [ ] **步骤 5：提交**

```bash
git add LICENSE NOTICE CONTRIBUTING.md CODE_OF_CONDUCT.md SECURITY.md SUPPORT.md CHANGELOG.md MIGRATION.md README.md README.zh-CN.md Makefile
git commit -m "docs(开源): 添加许可证治理与迁移文档"
```

### 任务 12：添加 GitHub Actions、GoReleaser 和仓库清理

**文件：**
- 创建：`.github/workflows/ci.yml`、`.github/workflows/release.yml`、`.github/PULL_REQUEST_TEMPLATE.md`、`.github/ISSUE_TEMPLATE/bug.yml`、`.github/ISSUE_TEMPLATE/feature.yml`、`.github/ISSUE_TEMPLATE/config.yml`、`.goreleaser.yaml`
- 修改：`.gitignore`、`.gitattributes`、`Makefile`
- 删除：`run_mysql_backup.sh`、`sql_backups.sh`、`sql_restore.sh`、`sql_binlog_restore.sh`、`sql_list_backups.sh`、`scripts/log_rotate.sh`、`example.config.ini`、`.DS_Store`

- [ ] **步骤 1：先写仓库结构检查**

在 `Makefile` 增加 `check-repo`，断言旧脚本不存在、`LICENSE` 存在、`go test ./...` 可运行、`.github/workflows/ci.yml` 和 `.goreleaser.yaml` 存在；用 `git ls-files --stage` 检查没有 `.DS_Store`，Go 与 Markdown 文件为 LF 行尾。

- [ ] **步骤 2：运行检查确认失败**

运行：`make check-repo`

预期：FAIL，因为旧脚本仍在根目录且 CI/Release 文件尚未创建。

- [ ] **步骤 3：实现 CI 和 Release**

`ci.yml` 在 Ubuntu 上运行 `gofmt -l`、`go vet ./...`、`go test ./...`、文档检查和 `make build`，再运行 MySQL 5.7/8.0/8.4 集成矩阵；在 macOS 上执行单元测试和 amd64/arm64 构建。`release.yml` 只在 `v*.*.*` 标签触发，调用 GoReleaser 生成 Linux/macOS amd64/arm64 二进制、源码包、SHA-256 和 Release notes。Issue/PR 模板要求复现步骤、环境、日志脱敏和测试证明。

- [ ] **步骤 4：清理旧运行时**

用 `git rm` 删除旧 Bash 文件、`example.config.ini`、`.DS_Store` 和危险的日志脚本；将新 Go 入口设置为可构建的唯一运行时，不把旧文件复制到 `legacy/`。

- [ ] **步骤 5：运行仓库检查确认通过**

运行：`make check-repo` 和 `git diff --check`

预期：均返回 0；`git ls-files --stage` 不包含 `.DS_Store`，所有新脚本（仅测试脚本）具有正确可执行权限。

- [ ] **步骤 6：提交**

```bash
git add .github .goreleaser.yaml .gitignore .gitattributes Makefile
git add -u run_mysql_backup.sh sql_backups.sh sql_restore.sh sql_binlog_restore.sh sql_list_backups.sh scripts/log_rotate.sh example.config.ini .DS_Store
git commit -m "ci(发布): 添加 GitHub CI 与跨平台 Release"
```

### 任务 13：全量验证和发布前安全审计

**文件：**
- 修改：必要时修复前述 Go、测试、文档或 CI 文件

- [ ] **步骤 1：运行格式化和静态检查**

运行：`gofmt -w $(find . -name '*.go' -not -path './vendor/*')`、`go vet ./...`、`go test ./...`

预期：格式化命令无输出，`go vet` 和测试返回 0。

- [ ] **步骤 2：运行命令级和集成验证**

运行：`make test`、`make integration`、`make check-docs`、`make check-repo`

预期：所有目标返回 0；MySQL 5.7、8.0、8.4 集成矩阵全部通过。

- [ ] **步骤 3：验证安全边界**

运行：`rg -n --hidden -g '!.git/**' -g '!docs/superpowers/**' 'password=|DB_PASSWORD=|source[[:space:]]+|your_password|yourusername' .`

预期：只允许示例文档中解释环境变量名称的安全引用，不出现密码值、Shell `source` 配置或占位 GitHub URL；假的命令测试确认日志和进程参数不含密码。

- [ ] **步骤 4：执行跨平台构建**

运行：`GOOS=linux GOARCH=amd64 go build ./cmd/dumpguard`、`GOOS=linux GOARCH=arm64 go build ./cmd/dumpguard`、`GOOS=darwin GOARCH=amd64 go build ./cmd/dumpguard`、`GOOS=darwin GOARCH=arm64 go build ./cmd/dumpguard`

预期：四个目标均返回 0。

- [ ] **步骤 5：检查 Git 差异和版本发布内容**

运行：`git status --short`、`git diff --check`、`go run ./cmd/dumpguard version`、`go run ./cmd/dumpguard --help`

预期：差异只包含本计划范围内的文件，帮助包含全部公开命令，版本输出包含 `v0.1.0` 注入格式；不得把用户原有未提交改动误加入提交。

- [ ] **步骤 6：提交发布前验证结果**

```bash
git add -A
git commit -m "chore(发布): 完成 DumpGuard v0.1.0 发布前验证"
```

## 计划自检

- 规格中的统一 CLI、YAML 配置、凭证安全、归档产物、全量恢复、PITR、测试矩阵、开源治理、迁移和跨平台发布分别由任务 2-13 覆盖。
- 已扫描计划文本，没有未完成占位词或未定义的实现步骤。
- `Runner`、`Config`、`Client`、`Manifest`、`Service`、`Request`、`Result`、`ErrConfirmationRequired`、`ErrPreRestoreBackup` 和 `archive.ErrChecksumMismatch` 的定义任务先于使用任务；CLI 只在任务 9 使用已完成的服务接口。
- 所有生产代码任务均先写测试、运行失败、实现最小代码、运行通过，再提交；配置、文档和仓库元数据任务使用独立检查命令验证。
- 计划明确了旧 Bash 文件的删除边界，避免把工作树中原有未提交改动直接混入重构提交。
