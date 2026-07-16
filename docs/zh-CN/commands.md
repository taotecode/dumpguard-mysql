# 命令参考

本参考文档说明公开的 `dumpguard` CLI。如果自动化脚本需要兼容多个版本，请以已安装版本的 `dumpguard <command> --help` 为准。

## 全局标志

全局标志可以出现在子命令之前或之后。

| 标志 | 含义 |
| --- | --- |
| `--config string` | YAML 配置文件。默认值：`dumpguard.yaml`。 |
| `--defaults-extra-file string` | 受保护的 MySQL option file；具有最高凭证优先级。 |
| `--dry-run` | 验证输入和前置条件，不修改数据库或归档。 |
| `--json` | 输出一个机器可读的 JSON 对象。 |
| `--timeout duration` | 每条外部命令的超时时间，例如 `30s` 或 `5m`。`0` 禁用单命令超时。 |
| `--verbose` | 启用诊断输出。 |
| `--yes` | 确认破坏性操作。 |
| `-h`, `--help` | 显示帮助。 |

## `config init`

在 `--config` 指定的位置（默认为 `dumpguard.yaml`）创建私有示例配置：

```console
dumpguard config init --config /etc/dumpguard/dumpguard.yaml
```

新文件使用 `0600` 权限且不包含密码。绝不覆盖已有文件。使用 `--dry-run` 可验证并输出解析后的目标路径，但不创建文件。

## `backup`

创建经验证的逻辑备份：

```console
dumpguard backup --database app --database audit --exclude-database scratch
```

`--database strings` 可重复使用，将操作限定到指定数据库。`--exclude-database strings` 也可重复使用。两者都省略时，使用已配置的发现和选择规则。每份已提交备份包含 `.sql.gz`、`.sha256` 和 `.manifest.json`；仅在成功提交后执行保留期清理。

## `list`

列出已提交的备份归档，不需要数据库凭证：

```console
dumpguard list --database app
```

`--database string` 选择数据库目录。省略时使用 `database.name`。只返回存在已提交 manifest 的归档。

## `verify`

验证归档三件套、校验和、gzip 流和 manifest，不连接 MySQL：

```console
dumpguard verify --backup /srv/dumpguard/app/2026/07/16/20260716T010203Z-app.sql.gz
```

`--backup string` 在实际使用中必填，且必须是绝对归档路径。相邻的 `.sha256` 和 `.manifest.json` 文件必须与归档匹配。

## `restore`

恢复经验证的全量备份：

```console
dumpguard restore --yes --backup /srv/dumpguard/app/2026/07/16/20260716T010203Z-app.sql.gz
```

`--backup string` 必须是绝对路径。真实恢复需要 `--yes`；`--dry-run` 不需要。Dry-run 会验证归档，但不连接或修改 MySQL。启用 `restore.create_pre_backup` 时，DumpGuard 会在应用 SQL 前创建经验证的恢复前备份。

## `pitr preview`

从连续的本地 binary log 生成可重放 SQL：

```console
dumpguard pitr preview \
  --from 2026-07-16T01:00:00Z \
  --to 2026-07-16T01:30:00Z
```

`--from string` 和 `--to string` 是必填的 RFC3339 时间戳，且 `--from` 必须早于 `--to`。DumpGuard 会选择经验证的基础备份，要求数字编号连续的 binlog 序列，并在私有目录中写入保留 SQL。保存返回的 `sql_file` 和 `sql_sha256` 以便 apply。

## `pitr apply`

应用 `pitr preview` 生成的 SQL：

```console
dumpguard pitr apply --yes \
  --sql-file /private/dumpguard-pitr/replay.sql \
  --sha256 0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef
```

`--sql-file string` 必须是绝对路径。`--sha256 string` 必须恰好包含 64 个十六进制字符，且必须与预览 SQL 匹配。真实 apply 需要 `--yes`；`--dry-run` 会验证参数和配置，不修改 MySQL。

## `version`

显示发布构建信息：

```console
dumpguard version
dumpguard version --json
```

记录包含 `schema_version`、`command`、`version`、`commit` 和 `build_date`。

## 内置帮助与补全

`dumpguard help [command]` 和 `dumpguard <command> --help` 显示 Cobra 生成的帮助。使用 `dumpguard completion [bash|fish|powershell|zsh]` 生成 shell completion 脚本，并按输出的 shell 专用说明安装。Completion 输出是脚本，因此不要与 `--json` 组合，也不要执行不可信 binary 生成的 completion。

## 文本与 JSON 输出

成功的文本输出是稳定的 `name=<JSON value>` 行，因此数组和字符串保留 JSON 引号：

```text
schema_version=1
command="version"
version="v0.1.0"
commit="abc123"
build_date="2026-07-16T00:00:00Z"
```

`--json` 向标准输出写入一个 JSON 对象。成功字段因命令而异，但使用以下 schema：

```json
{"schema_version":1,"command":"pitr preview","sql_file":"/private/dumpguard-pitr/replay.sql","sql_sha256":"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef","lines":42,"transactions":3}
```

常见成功字段包括 `schema_version`、`command`、`dry_run`、`config_path`、`archive`、`database`、`table_count`、`items`、`pruned`、`sql_file`、`sql_sha256`、`lines` 和 `transactions`。归档项可包含 `archive`、`checksum`、`manifest`、`database`、`created_at`、`checksum_valid` 和 `sha256`。

错误写入标准错误。文本错误以 `dumpguard: ` 开头。JSON 错误始终包含 `schema_version`、`code` 和 `message`；恢复和 PITR 失败还可能包含 `stage` 和 `sql_file`：

```json
{"schema_version":1,"code":1,"message":"PITR failed at apply SQL; SQL retained at \"/private/dumpguard-pitr/replay.sql\": mysql failed","stage":"apply SQL","sql_file":"/private/dumpguard-pitr/replay.sql"}
```

请将 schema 视为带版本的接口。自动化应接受未知字段，并按 `schema_version` 分支处理。

## 退出码

| 代码 | 含义 |
| --- | --- |
| `0` | 成功。 |
| `1` | 运行时、MySQL、归档、验证或 I/O 失败。 |
| `2` | 参数、配置或凭证无效，`config init` 目标已存在，或缺少 `--yes`。 |
| `124` | 外部命令超过 `--timeout`。 |
| `130` | 操作被取消，包括 `SIGINT` 或 `SIGTERM`。 |

同时使用退出码和结构化错误字段；不要解析本地化的周边文档文字。
