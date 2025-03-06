# MySQL 数据库备份恢复解决方案

这是一套完整的 MySQL 数据库备份恢复解决方案，支持多环境多系统，使用 mysqldump 工具进行高效备份，并提供完整的恢复功能。本方案适用于 MySQL 5.7 及以上版本。

## 功能特点

- **简单高效**：使用 mysqldump 进行数据库备份，配置简单，易于使用
- **多环境支持**：适用于各种 Linux/Unix/macOS 环境
- **多架构支持**：支持 x86_64 和 ARM 架构（包括 Apple Silicon）
- **自动化管理**：按年/月/日自动组织备份文件
- **智能清理**：自动清理过期的旧备份，并清理空目录
- **完整恢复**：支持全量备份恢复
- **详细日志**：提供详细的操作日志和错误处理
- **可配置性**：通过配置文件灵活定制备份和恢复参数

## 系统兼容性

本解决方案已在以下系统环境测试通过：

- **Linux 发行版**：
  - CentOS/RHEL 7/8/9
  - Debian 10/11
  - Ubuntu 18.04/20.04/22.04
  
- **其他系统**：
  - macOS (Intel 和 Apple Silicon)

- **处理器架构**：
  - x86_64 (AMD64)
  - ARM64 (包括 Apple Silicon M1/M2/M3)

- **Docker 环境**：
  - Docker 20.10+
  - Docker Compose v2+

## 脚本说明

本解决方案包含以下脚本：

1. **sql_backups.sh**：数据库备份脚本，使用 mysqldump 进行备份
2. **sql_restore.sh**：数据库恢复脚本，用于恢复 mysqldump 备份

## 配置说明

配置文件 `config.ini` 包含以下主要配置项：

```ini
# MySQL 备份恢复配置文件

[database]
# 数据库连接信息
DB_USER=root
DB_PASSWORD=your_password
DB_HOST=localhost
DB_PORT=3306
DB_NAME=your_database

[backup]
# 备份配置
BACKUP_ROOT=/data/mysql_backups
BACKUP_RETAIN_DAYS=365
KEEP_UNCOMPRESSED=false
VERIFY_BACKUP=true

[restore]
# 恢复配置
VERIFY_RESTORE=true

[commands]
# 命令路径配置
MYSQLDUMP_CMD=mysqldump
MYSQL_CMD=mysql
```

## 使用说明

### 创建配置文件

首次使用可以创建默认配置文件：

```bash
./sql_backups.sh --config
```

或

```bash
./sql_restore.sh --config
```

### 执行备份

```bash
./sql_backups.sh [选项]
```

选项：
- `--verbose`：显示详细信息
- `--config`：创建默认配置文件
- `--help`：显示帮助信息

备份文件将按照 `BACKUP_ROOT/年份/月份/日期.tgz` 的格式保存，例如：`/data/mysql_backups/2024/03/15.tgz`

### 恢复备份

```bash
./sql_restore.sh [选项] 2024 03 15  # 恢复 2024年3月15日 的备份
```

选项：
- `--verbose`：显示详细信息
- `--config`：创建默认配置文件
- `--skip-verify`：跳过恢复验证
- `--help`：显示帮助信息

## 备份策略建议

1. **定时备份**：建议通过 crontab 设置定时备份任务
   ```bash
   # 每天凌晨 2 点执行备份
   0 2 * * * /path/to/sql_backups.sh >> /var/log/mysql_backup.log 2>&1
   ```

2. **备份验证**：默认开启备份验证功能，确保备份的完整性

3. **异地备份**：建议将备份文件同步到异地存储
   ```bash
   # 例如使用 rsync 同步到远程服务器
   rsync -avz /data/mysql_backups user@remote-server:/backup/mysql/
   ```

## 安全建议

1. **数据库凭证保护**：确保配置文件的权限设置为 600，防止未授权访问

2. **备份加密**：对于敏感数据，可考虑对备份文件进行加密

3. **定期测试恢复**：定期测试备份恢复流程，确保备份有效