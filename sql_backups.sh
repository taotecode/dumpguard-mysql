#!/bin/bash

# MySQL数据库备份脚本 (使用 mysqldump)
# 支持多环境多系统，兼容 MySQL 5.7 及以上版本，提供备份验证和压缩功能

# 脚本目录
SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"

# 配置文件路径
CONFIG_FILE="${SCRIPT_DIR}/config.ini"

# 颜色定义
GREEN='\033[0;32m'
RED='\033[0;31m'
YELLOW='\033[0;33m'
BLUE='\033[0;34m'
NC='\033[0m' # No Color

# 默认选项
KEEP_UNCOMPRESSED=false  # 默认不保留未压缩的备份
VERBOSE=false          # 默认不显示详细输出
VERIFY_BACKUP=false    # 默认不验证备份

# 打印带颜色的消息
print_message() {
    local color=$1
    local message=$2
    echo -e "${color}${message}${NC}" >&2
}

# 打印详细信息
print_verbose() {
    if [ "$VERBOSE" = true ]; then
        print_message $BLUE "$1"
    fi
}

# 打印错误信息并退出
error_exit() {
    print_message $RED "错误: $1"
    exit 1
}

# 检查命令是否执行成功
check_command_status() {
    local status=$1
    local message=$2
    if [ $status -ne 0 ]; then
        error_exit "$message (错误码: $status)"
    fi
}

# =================== 默认配置 ===================
# 数据库配置
DB_USER="root"
DB_PASSWORD="your_password"
DB_HOST="localhost"
DB_PORT="3306"
DB_NAME="all"

# 备份目录配置
BACKUP_ROOT="/data/mysql_backups"  # 备份根目录
BACKUP_RETAIN_DAYS=365             # 备份保留天数（一年）

# 排除的系统数据库
EXCLUDE_DBS="mysql,information_schema,performance_schema,sys"

# 命令路径
MYSQLDUMP_CMD="mysqldump"
MYSQL_CMD="mysql"

# =================== 函数定义 ===================

# 安全地获取配置值
get_config_value() {
    local section=$1
    local key=$2
    local value=""
    
    if [ -f "${CONFIG_FILE}" ]; then
        value=$(sed -n "/^\[${section}\]/,/^\[/p" "${CONFIG_FILE}" | grep "^${key}=" | head -1 | cut -d'=' -f2-)
    fi
    
    echo "$value"
}

# 读取配置文件
read_config() {
    if [ ! -f "${CONFIG_FILE}" ]; then
        print_message $YELLOW "配置文件不存在: ${CONFIG_FILE}"
        print_message $YELLOW "将使用默认配置"
        return
    fi
    
    print_message $BLUE "读取配置文件: ${CONFIG_FILE}"
    
    # 读取数据库配置
    local db_user=$(get_config_value "database" "DB_USER")
    local db_password=$(get_config_value "database" "DB_PASSWORD")
    local db_host=$(get_config_value "database" "DB_HOST")
    local db_port=$(get_config_value "database" "DB_PORT")
    local db_name=$(get_config_value "database" "DB_NAME")
    
    # 读取备份配置
    local backup_root=$(get_config_value "backup" "BACKUP_ROOT")
    local backup_retain_days=$(get_config_value "backup" "BACKUP_RETAIN_DAYS")
    local keep_uncompressed=$(get_config_value "backup" "KEEP_UNCOMPRESSED")
    local verify_backup=$(get_config_value "backup" "VERIFY_BACKUP")
    local exclude_dbs=$(get_config_value "backup" "EXCLUDE_DBS")
    
    # 读取命令配置
    local mysqldump_cmd=$(get_config_value "commands" "MYSQLDUMP_CMD")
    local mysql_cmd=$(get_config_value "commands" "MYSQL_CMD")
    
    # 更新变量（如果配置文件中有设置）
    [ -n "$db_user" ] && DB_USER="$db_user"
    [ -n "$db_password" ] && DB_PASSWORD="$db_password"
    [ -n "$db_host" ] && DB_HOST="$db_host"
    [ -n "$db_port" ] && DB_PORT="$db_port"
    [ -n "$db_name" ] && DB_NAME="$db_name"
    [ -n "$backup_root" ] && BACKUP_ROOT="$backup_root"
    [ -n "$backup_retain_days" ] && BACKUP_RETAIN_DAYS="$backup_retain_days"
    [ -n "$mysqldump_cmd" ] && MYSQLDUMP_CMD="$mysqldump_cmd"
    [ -n "$mysql_cmd" ] && MYSQL_CMD="$mysql_cmd"
    [ -n "$exclude_dbs" ] && EXCLUDE_DBS="$exclude_dbs"
    
    # 布尔值需要特殊处理
    if [ -n "$keep_uncompressed" ]; then
        case "${keep_uncompressed,,}" in
            "false"|"no"|"0")
                KEEP_UNCOMPRESSED=false
                ;;
            "true"|"yes"|"1")
                KEEP_UNCOMPRESSED=true
                ;;
        esac
    fi
    
    if [ -n "$verify_backup" ]; then
        case "${verify_backup,,}" in
            "true"|"yes"|"1")
                VERIFY_BACKUP=true
                ;;
            "false"|"no"|"0")
                VERIFY_BACKUP=false
                ;;
        esac
    fi
    
    print_message $GREEN "配置文件读取成功"
}

# 创建默认配置文件
create_default_config() {
    if [ -f "${CONFIG_FILE}" ]; then
        print_message $YELLOW "配置文件已存在: ${CONFIG_FILE}"
        echo -e "是否覆盖现有配置？(y/n) " >&2
        read -n 1 -r
        echo >&2
        if [[ ! $REPLY =~ ^[Yy]$ ]]; then
            print_message $YELLOW "已取消配置文件创建"
            return
        fi
    fi
    
    print_message $BLUE "创建默认配置文件..."
    
    cat > "${CONFIG_FILE}" << EOF
# MySQL 备份配置文件

[database]
DB_USER=${DB_USER}
DB_PASSWORD=${DB_PASSWORD}
DB_HOST=${DB_HOST}
DB_PORT=${DB_PORT}
# 默认备份的数据库，all表示所有数据库
DB_NAME=${DB_NAME}

[backup]
# 备份根目录路径
BACKUP_ROOT=${BACKUP_ROOT}
# 备份保留天数，超过此天数的备份将被自动清理（0表示不清理）
BACKUP_RETAIN_DAYS=${BACKUP_RETAIN_DAYS}
# 是否保留未压缩的SQL文件
KEEP_UNCOMPRESSED=${KEEP_UNCOMPRESSED}
# 是否验证备份完整性
VERIFY_BACKUP=${VERIFY_BACKUP}
# 排除系统数据库列表，使用逗号分隔，仅在DB_NAME=all时生效
# 常见系统数据库: mysql,sys,information_schema,performance_schema
EXCLUDE_DBS=${EXCLUDE_DBS}

[commands]
# mysqldump命令路径
MYSQLDUMP_CMD=${MYSQLDUMP_CMD}
# mysql命令路径
MYSQL_CMD=${MYSQL_CMD}
EOF
    
    # 设置安全权限
    chmod 600 "${CONFIG_FILE}"
    
    print_message $GREEN "默认配置文件已创建: ${CONFIG_FILE}"
}

# 获取数据库列表
get_database_list() {
    print_verbose "获取数据库列表..."
    
    # 创建临时配置文件
    local mysql_config_file="/tmp/mysql_backup_config_$$.cnf"
    cat > "${mysql_config_file}" << EOF
[client]
user=${DB_USER}
password=${DB_PASSWORD}
host=${DB_HOST}
port=${DB_PORT}
EOF
    chmod 600 "${mysql_config_file}"
    
    # 获取所有数据库列表
    local all_dbs=$(${MYSQL_CMD} --defaults-extra-file=${mysql_config_file} -e "SHOW DATABASES;" | grep -v "Database")
    
    # 删除临时配置文件
    rm -f "${mysql_config_file}"
    
    # 如果指定了特定数据库，则直接返回
    if [ "${DB_NAME}" != "all" ] && [ "${DB_NAME}" != "ALL" ]; then
        echo "${DB_NAME}"
        return
    fi
    
    # 处理排除的数据库
    local exclude_list=$(echo "${EXCLUDE_DBS}" | tr ',' ' ')
    local result=""
    
    for db in $all_dbs; do
        local exclude=false
        for exclude_db in $exclude_list; do
            if [ "$db" = "$exclude_db" ]; then
                exclude=true
                break
            fi
        done
        
        if [ "$exclude" = false ]; then
            result="${result} ${db}"
        fi
    done
    
    echo "$result"
}

# 检查并创建目录
create_backup_dir() {
    local year=$(date +%Y)
    local month=$(date +%m)
    local db_name=$1
    local backup_dir="${BACKUP_ROOT}/${year}/${month}/${db_name}"
    
    print_verbose "创建备份目录: ${backup_dir}"
    if [ ! -d "${backup_dir}" ]; then
        mkdir -p "${backup_dir}"
        check_command_status $? "无法创建备份目录 ${backup_dir}"
    fi
    
    echo "${backup_dir}"
}

# 检查必要的命令是否存在
check_commands() {
    print_verbose "检查必要的命令..."
    
    # 检查 mysqldump 是否存在
    if ! command -v "${MYSQLDUMP_CMD}" >/dev/null 2>&1; then
        error_exit "找不到 ${MYSQLDUMP_CMD} 命令，请确保已安装 MySQL 客户端工具"
    fi
    
    # 检查 mysql 是否存在
    if ! command -v "${MYSQL_CMD}" >/dev/null 2>&1; then
        error_exit "找不到 ${MYSQL_CMD} 命令，请确保已安装 MySQL 客户端工具"
    fi
    
    # 检查 tar 和 gzip 是否存在
    if ! command -v "tar" >/dev/null 2>&1 || ! command -v "gzip" >/dev/null 2>&1; then
        error_exit "找不到 tar 或 gzip 命令，请安装这些工具"
    fi
    
    print_verbose "所有必要的命令均已找到"
}

# 测试数据库连接
test_db_connection() {
    print_verbose "测试数据库连接..."
    
    ${MYSQL_CMD} --user=${DB_USER} --password=${DB_PASSWORD} \
        --host=${DB_HOST} --port=${DB_PORT} \
        -e "SELECT 1;" >/dev/null 2>&1
    
    if [ $? -ne 0 ]; then
        error_exit "无法连接到数据库，请检查数据库配置"
    fi
    
    print_verbose "数据库连接测试成功"
}

# 验证备份
verify_backup() {
    local backup_sql=$1
    
    print_message $BLUE "验证备份文件..."
    
    # 检查文件是否存在
    if [ ! -f "${backup_sql}" ]; then
        print_message $RED "备份文件不存在: ${backup_sql}"
        return 1
    fi
    
    # 检查备份文件大小
    local file_size=$(stat -c%s "${backup_sql}" 2>/dev/null || stat -f%z "${backup_sql}")
    if [ $? -ne 0 ] || [ $file_size -eq 0 ]; then
        print_message $RED "备份文件为空或无法访问: ${backup_sql}"
        return 1
    fi
    
    print_message $BLUE "备份文件大小: $(du -h "${backup_sql}" | cut -f1)"
    
    # 检查文件内容是否包含预期的 SQL 内容
    local head_content=$(head -n 20 "${backup_sql}")
    if ! echo "${head_content}" | grep -q "MySQL dump"; then
        print_message $RED "备份文件不包含有效的 MySQL 转储内容"
        return 1
    fi
    
    print_message $GREEN "备份验证通过"
    return 0
}

# 执行备份
do_backup() {
    local db_name=$1
    local backup_dir=$2
    local date_str=$(date +%d)
    local backup_path="${backup_dir}/${date_str}"
    local backup_sql="${backup_path}.sql"
    local final_backup="${backup_path}.tgz"
    
    # 检查是否已存在备份
    if [ -f "${final_backup}" ]; then
        print_message $YELLOW "警告: 今日备份已存在: ${final_backup}"
        echo -e "是否覆盖现有备份？(y/n) " >&2
        read -n 1 -r
        echo >&2
        if [[ ! $REPLY =~ ^[Yy]$ ]]; then
            print_message $YELLOW "已取消备份操作"
            return 1
        fi
        print_message $BLUE "正在删除旧备份..."
        rm -f "${final_backup}"
        [ -f "${backup_sql}" ] && rm -f "${backup_sql}"
    fi
    
    print_message $GREEN "开始备份数据库: ${db_name}..."
    print_message $BLUE "备份目录: ${backup_dir}"
    print_message $BLUE "备份文件: ${final_backup}"
    
    # 创建临时备份目录（如果需要）
    local backup_dir_path=$(dirname "${backup_sql}")
    if [ ! -d "${backup_dir_path}" ]; then
        mkdir -p "${backup_dir_path}"
        check_command_status $? "无法创建备份目录 ${backup_dir_path}"
    fi
    
    # 创建执行备份的临时日志文件
    local backup_log="/tmp/mysql_backup_$$.log"
    
    # 执行备份命令
    print_message $YELLOW "正在执行备份..."
    if [ "$VERBOSE" = true ]; then
        print_message $YELLOW "执行以下命令："
        print_message $YELLOW "${MYSQLDUMP_CMD} --user=${DB_USER} --password=*** --host=${DB_HOST} --port=${DB_PORT} ${db_name} [其他选项] > ${backup_sql}"
    fi
    
    # 备份选项
    local dump_options="--add-drop-table --add-drop-database --create-options --triggers --routines --events --single-transaction"
    
    # 执行备份
    ${MYSQLDUMP_CMD} --user=${DB_USER} --password=${DB_PASSWORD} \
        --host=${DB_HOST} --port=${DB_PORT} \
        ${dump_options} "${db_name}" > "${backup_sql}" 2> "${backup_log}"
    
    local status=$?
    if [ $status -ne 0 ]; then
        print_message $RED "备份失败，查看错误日志："
        cat "${backup_log}" >&2
        rm -f "${backup_sql}" "${backup_log}"
        exit 1
    fi
    
    print_message $GREEN "数据库 ${db_name} 备份成功完成！"
    
    # 验证备份
    if [ "$VERIFY_BACKUP" = true ]; then
        verify_backup "${backup_sql}"
        if [ $? -ne 0 ]; then
            print_message $RED "备份验证失败，中止操作"
            rm -f "${backup_sql}" "${backup_log}"
            exit 1
        fi
    fi
    
    # 压缩备份
    print_message $BLUE "压缩备份文件..."
    if [ "$VERBOSE" = true ]; then
        print_message $YELLOW "执行以下命令："
        print_message $YELLOW "tar -czf ${final_backup} -C ${backup_dir} ${date_str}.sql"
    fi
    
    # 移动到备份目录并压缩
    tar -czf "${final_backup}" -C "${backup_dir}" "${date_str}.sql" 2> "${backup_log}"
    status=$?
    
    if [ $status -ne 0 ]; then
        print_message $RED "备份压缩失败，查看错误日志："
        cat "${backup_log}" >&2
        exit 1
    fi
    
    print_message $GREEN "备份压缩完成！"
    
    # 处理未压缩的备份
    if [ "$KEEP_UNCOMPRESSED" = true ]; then
        print_verbose "保留未压缩的备份文件: ${backup_sql}"
    else
        print_verbose "删除未压缩的备份文件..."
        rm -f "${backup_sql}"
    fi
    
    # 清理临时日志
    rm -f "${backup_log}"
    
    # 显示备份文件信息
    local backup_size=$(du -h "${final_backup}" | cut -f1)
    print_message $GREEN "备份完成:"
    print_message $BLUE "- 备份文件: ${final_backup}"
    print_message $BLUE "- 备份大小: ${backup_size}"
    
    return 0
}

# 清理旧备份
cleanup_old_backups() {
    print_message $BLUE "清理旧备份文件..."
    
    # 如果 BACKUP_RETAIN_DAYS 为 0，表示不清理
    if [ $BACKUP_RETAIN_DAYS -eq 0 ]; then
        print_message $YELLOW "已禁用旧备份清理"
        return
    fi
    
    # 获取日期
    local current_date=$(date +%s)
    local deleted_count=0
    local error_count=0
    
    # 递归查找所有备份文件
    print_verbose "查找 ${BACKUP_ROOT} 下的备份文件..."
    
    # 查找所有的 .tgz 备份文件
    find "${BACKUP_ROOT}" -type f -name "*.tgz" | while read backup_file; do
        # 提取日期部分
        # 期望格式: /path/to/backup/YYYY/MM/DB_NAME/DD.tgz
        local file_date_parts=$(echo "${backup_file}" | grep -oE '/[0-9]{4}/[0-9]{2}/[^/]+/[0-9]{2}\.tgz$')
        
        if [ -n "${file_date_parts}" ]; then
            # 提取年、月、日
            local year=$(echo "${file_date_parts}" | cut -d'/' -f2)
            local month=$(echo "${file_date_parts}" | cut -d'/' -f3)
            local day=$(echo "${file_date_parts}" | cut -d'/' -f5 | cut -d'.' -f1)
            
            # 转换成时间戳
            local file_date=$(date -d "${year}-${month}-${day}" +%s 2>/dev/null || date -j -f "%Y-%m-%d" "${year}-${month}-${day}" +%s 2>/dev/null)
            
            # 如果转换失败，尝试手动计算时间戳（简单估算）
            if [ $? -ne 0 ]; then
                local days_since_epoch=$(( (year - 1970) * 365 + (month - 1) * 30 + (day - 1) ))
                local file_date=$(( days_since_epoch * 86400 ))
            fi
            
            # 计算文件年龄（天数）
            local file_age_seconds=$(( current_date - file_date ))
            local file_age_days=$(( file_age_seconds / 86400 ))
            
            # 如果文件超过保留天数，则删除
            if [ $file_age_days -gt $BACKUP_RETAIN_DAYS ]; then
                print_verbose "删除旧备份: ${backup_file} (${file_age_days} 天前)"
                rm -f "${backup_file}"
                
                if [ $? -eq 0 ]; then
                    deleted_count=$((deleted_count + 1))
                else
                    error_count=$((error_count + 1))
                fi
                
                # 同时删除对应的 .sql 文件（如果存在）
                local sql_file="${backup_file%.tgz}.sql"
                if [ -f "${sql_file}" ]; then
                    rm -f "${sql_file}"
                fi
            fi
        fi
    done
    
    # 删除空目录
    find "${BACKUP_ROOT}" -type d -empty -delete 2>/dev/null
    
    if [ $deleted_count -gt 0 ]; then
        print_message $GREEN "已清理 ${deleted_count} 个旧备份文件"
    else
        print_message $BLUE "没有需要清理的旧备份"
    fi
    
    if [ $error_count -gt 0 ]; then
        print_message $YELLOW "警告: ${error_count} 个文件无法删除"
    fi
}

# 显示使用方法
show_usage() {
    print_message $YELLOW "使用方法: $0 [选项]"
    print_message $YELLOW "选项:"
    print_message $YELLOW "  --config             创建默认配置文件"
    print_message $YELLOW "  --verbose            显示详细输出"
    print_message $YELLOW "  --keep-uncompressed  保留未压缩的备份"
    print_message $YELLOW "  --verify             验证备份"
    print_message $YELLOW "  --skip-verify        跳过备份验证"
    print_message $YELLOW "  --db=NAME            指定要备份的数据库名称"
    print_message $YELLOW "  --help               显示此帮助信息"
    exit 1
}

# 解析命令行参数
parse_args() {
    while [[ "$#" -gt 0 ]]; do
        case $1 in
            --config)
                create_default_config
                exit 0
                ;;
            --verbose)
                VERBOSE=true
                ;;
            --keep-uncompressed)
                KEEP_UNCOMPRESSED=true
                ;;
            --verify)
                VERIFY_BACKUP=true
                ;;
            --skip-verify)
                VERIFY_BACKUP=false
                ;;
            --db=*)
                DB_NAME="${1#*=}"
                ;;
            -h|--help)
                show_usage
                ;;
            *)
                print_message $RED "未知选项: $1"
                show_usage
                ;;
        esac
        shift
    done
}

# 主程序
main() {
    print_message $GREEN "MySQL 备份脚本 (使用 mysqldump)"
    print_message $GREEN "======================================="
    
    # 解析命令行参数
    parse_args "$@"
    
    # 读取配置文件
    read_config
    
    # 检查所需命令
    check_commands
    
    # 测试数据库连接
    test_db_connection
    
    # 获取要备份的数据库列表
    local db_list=$(get_database_list)
    
    if [ -z "$db_list" ]; then
        error_exit "没有找到要备份的数据库"
    fi
    
    print_message $BLUE "将备份以下数据库: $db_list"
    
    # 为每个数据库执行备份
    for db in $db_list; do
        # 创建备份目录
        backup_dir=$(create_backup_dir "$db")
        
        # 执行备份
        do_backup "$db" "$backup_dir"
    done
    
    # 清理旧备份
    cleanup_old_backups
    
    print_message $GREEN "备份操作完成！"
}

# 执行主程序
main "$@"