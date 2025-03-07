#!/bin/bash

# MySQL数据库恢复脚本 (使用 mysqldump 备份)
# 支持多环境多系统，兼容 MySQL 5.7 及以上版本

# 脚本目录
SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"

# 配置文件路径
CONFIG_FILE="${SCRIPT_DIR}/config.ini"

# =================== 默认配置部分 ===================
# 数据库配置
DB_USER="root"
DB_PASSWORD="your_password"
DB_HOST="localhost" 
DB_PORT="3306"

# 备份目录配置
BACKUP_ROOT="/data/mysql_backups"  # 备份根目录

# 命令路径
MYSQLDUMP_CMD="mysqldump"
MYSQL_CMD="mysql"

# 日志目录
LOG_DIR="/var/log/mysql_backup"
LOG_FILE="${LOG_DIR}/mysql_restore_$$.log"

# 恢复前备份
PRE_RESTORE_BACKUP=true
PRE_RESTORE_BACKUP_DIR="/data/mysql_pre_restore_backups"

# 默认选项
VERBOSE=false        # 默认不显示详细输出
VERIFY_RESTORE=true  # 默认验证恢复
RESTORE_DB=""        # 默认不指定恢复的数据库

# 颜色定义
GREEN='\033[0;32m'
RED='\033[0;31m'
YELLOW='\033[0;33m'
BLUE='\033[0;34m'
NC='\033[0m' # No Color

# =================== 函数定义 ===================

# 打印带颜色的消息并记录日志
print_message() {
    local color=$1
    local message=$2
    echo -e "${color}${message}${NC}" >&2
    
    # 确保日志目录存在
    if [ ! -d "$(dirname "${LOG_FILE}")" ]; then
        mkdir -p "$(dirname "${LOG_FILE}")" || {
            echo "无法创建日志目录: $(dirname "${LOG_FILE}")" >&2
            # 如果无法创建日志目录，使用临时日志文件
            LOG_FILE="/tmp/mysql_restore_$$.log"
            echo "将使用临时日志文件: ${LOG_FILE}" >&2
        }
    fi
    
    echo "$(date '+%Y-%m-%d %H:%M:%S') - ${message}" >> "${LOG_FILE}"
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
    print_message $YELLOW "查看详细日志: ${LOG_FILE}"
    exit 1
}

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
        print_verbose "配置文件不存在: ${CONFIG_FILE}"
        print_verbose "使用默认配置"
        return
    fi
    
    print_verbose "读取配置文件: ${CONFIG_FILE}"
    
    # 读取数据库配置
    local db_user=$(get_config_value "database" "DB_USER")
    local db_password=$(get_config_value "database" "DB_PASSWORD")
    local db_host=$(get_config_value "database" "DB_HOST")
    local db_port=$(get_config_value "database" "DB_PORT")
    
    # 读取备份配置
    local backup_root=$(get_config_value "backup" "BACKUP_ROOT")
    
    # 读取恢复配置
    local verify_restore=$(get_config_value "restore" "VERIFY_RESTORE")
    local pre_restore_backup=$(get_config_value "restore" "PRE_RESTORE_BACKUP")
    local pre_restore_backup_dir=$(get_config_value "restore" "PRE_RESTORE_BACKUP_DIR")
    
    # 读取日志配置
    local log_dir=$(get_config_value "log" "LOG_DIR")
    
    # 读取命令配置
    local mysqldump_cmd=$(get_config_value "commands" "MYSQLDUMP_CMD")
    local mysql_cmd=$(get_config_value "commands" "MYSQL_CMD")
    
    # 更新变量（如果配置文件中有设置）
    [ -n "$db_user" ] && DB_USER="$db_user"
    [ -n "$db_password" ] && DB_PASSWORD="$db_password"
    [ -n "$db_host" ] && DB_HOST="$db_host"
    [ -n "$db_port" ] && DB_PORT="$db_port"
    [ -n "$backup_root" ] && BACKUP_ROOT="$backup_root"
    [ -n "$mysql_cmd" ] && MYSQL_CMD="$mysql_cmd"
    [ -n "$mysqldump_cmd" ] && MYSQLDUMP_CMD="$mysqldump_cmd"
    
    # 如果配置文件中有日志目录设置，更新日志文件路径
    if [ -n "$log_dir" ]; then
        LOG_DIR="$log_dir"
        LOG_FILE="${LOG_DIR}/mysql_restore_$$.log"
    fi
    
    # 恢复前备份设置
    if [ -n "$pre_restore_backup" ]; then
        case "${pre_restore_backup,,}" in
            "false"|"no"|"0")
                PRE_RESTORE_BACKUP=false
                ;;
            "true"|"yes"|"1")
                PRE_RESTORE_BACKUP=true
                ;;
        esac
    fi
    
    [ -n "$pre_restore_backup_dir" ] && PRE_RESTORE_BACKUP_DIR="$pre_restore_backup_dir"
    
    # 布尔值需要特殊处理
    if [ -n "$verify_restore" ]; then
        case "${verify_restore,,}" in
            "false"|"no"|"0")
                VERIFY_RESTORE=false
                ;;
            "true"|"yes"|"1")
                VERIFY_RESTORE=true
                ;;
        esac
    fi
    
    print_verbose "配置文件读取成功"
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
# MySQL 恢复配置文件

[database]
DB_USER=${DB_USER}
DB_PASSWORD=${DB_PASSWORD}
DB_HOST=${DB_HOST}
DB_PORT=${DB_PORT}

[backup]
BACKUP_ROOT=${BACKUP_ROOT}

[restore]
VERIFY_RESTORE=${VERIFY_RESTORE}
PRE_RESTORE_BACKUP=${PRE_RESTORE_BACKUP}
PRE_RESTORE_BACKUP_DIR=${PRE_RESTORE_BACKUP_DIR}

[log]
LOG_DIR=${LOG_DIR}

[commands]
MYSQLDUMP_CMD=${MYSQLDUMP_CMD}
MYSQL_CMD=${MYSQL_CMD}
EOF
    
    # 设置安全权限
    chmod 600 "${CONFIG_FILE}"
    
    print_message $GREEN "默认配置文件已创建: ${CONFIG_FILE}"
    exit 0
}

# 显示使用方法
show_usage() {
    print_message $YELLOW "使用方法: $0 [选项] <年份> <月份> <日期>"
    print_message $YELLOW "选项:"
    print_message $YELLOW "  --config                创建默认配置文件"
    print_message $YELLOW "  --verbose               显示详细输出"
    print_message $YELLOW "  --skip-verify           跳过恢复验证"
    print_message $YELLOW "  --db=NAME               指定要恢复的数据库名称"
    print_message $YELLOW "  --help                  显示此帮助信息"
    print_message $YELLOW "示例: $0 2024 03 15"
    exit 1
}

# 验证输入参数
validate_input() {
    if [[ ! $1 =~ ^[0-9]{4}$ ]] || [[ ! $2 =~ ^[0-9]{2}$ ]] || [[ ! $3 =~ ^[0-9]{2}$ ]]; then
        error_exit "请输入正确的日期格式"
    fi
    
    # 检查日期有效性（简单验证，不完全准确但足够使用）
    local year=$1
    local month=$2
    local day=$3
    
    # 检查月份和日期范围
    if [ "$month" -lt 1 ] || [ "$month" -gt 12 ]; then
        error_exit "月份必须在 1-12 之间"
    fi
    
    local max_days=31
    case "$month" in
        04|06|09|11) max_days=30 ;;
        02)
            # 闰年判断 (2月)
            if (( year % 400 == 0 )) || (( year % 4 == 0 && year % 100 != 0 )); then
                max_days=29
            else
                max_days=28
            fi
            ;;
    esac
    
    if [ "$day" -lt 1 ] || [ "$day" -gt "$max_days" ]; then
        error_exit "日期 $day 不是 $year 年 $month 月的有效日期"
    fi
}

# 全局变量存储备份文件路径
FOUND_BACKUP_FILE=""

# 全局变量存储SQL文件路径
FOUND_SQL_FILE=""

# 查询备份文件
find_backup_file() {
    local year=$1
    local month=$2
    local day=$3
    local db_name=$4
    
    # 格式化月份和日期，确保两位数格式
    month=$(printf "%02d" "$month")
    day=$(printf "%02d" "$day")
    
    # 检查是否提供了数据库名称
    if [ -z "$db_name" ]; then
        print_message $RED "错误: 未指定数据库名称，无法查找备份文件"
        error_exit "必须指定要恢复的数据库名称。使用 --db=NAME 参数。"
    fi
    
    # 新的备份文件路径格式：备份目录/年份/月份/数据库名/日期.tgz
    local backup_file="${BACKUP_ROOT}/${year}/${month}/${db_name}/${day}.tgz"
    
    print_message $BLUE "查找备份文件: $backup_file"
    
    # 添加更详细的调试信息
    print_verbose "备份根目录: $BACKUP_ROOT"
    print_verbose "检查目录是否存在: $(dirname "$backup_file")"
    
    # 检查备份目录是否存在
    if [ ! -d "$(dirname "$backup_file")" ]; then
        print_message $RED "备份目录不存在: $(dirname "$backup_file")"
        # 尝试查找类似的目录
        print_message $YELLOW "尝试查找备份目录..."
        if [ -d "$BACKUP_ROOT/$year/$month" ]; then
            print_message $YELLOW "找到月份目录: $BACKUP_ROOT/$year/$month"
            print_message $YELLOW "包含以下数据库目录:"
            ls -la "$BACKUP_ROOT/$year/$month" 2>/dev/null || echo "无法列出目录内容"
        elif [ -d "$BACKUP_ROOT/$year" ]; then
            print_message $YELLOW "找到年份目录: $BACKUP_ROOT/$year"
            print_message $YELLOW "包含以下月份目录:"
            ls -la "$BACKUP_ROOT/$year" 2>/dev/null || echo "无法列出目录内容"
        else
            print_message $YELLOW "年份目录不存在: $BACKUP_ROOT/$year"
            print_message $YELLOW "备份根目录包含以下内容:"
            ls -la "$BACKUP_ROOT" 2>/dev/null || echo "无法列出目录内容"
        fi
    fi
    
    # 检查文件是否存在
    if [ ! -f "$backup_file" ]; then
        print_message $RED "备份文件不存在: $backup_file"
        
        # 尝试查找其他可能的格式
        print_message $YELLOW "尝试查找其他格式的备份文件..."
        
        # 检查不带前导零的路径
        local alt_month="${month#0}"
        local alt_day="${day#0}"
        local alt_file="${BACKUP_ROOT}/${year}/${alt_month}/${db_name}/${alt_day}.tgz"
        
        if [ -f "$alt_file" ]; then
            print_message $GREEN "找到替代文件: $alt_file"
            backup_file="$alt_file"
        else
            # 在当前数据库目录下查找所有tgz文件
            if [ -d "${BACKUP_ROOT}/${year}/${month}/${db_name}" ]; then
                local found_files=$(find "${BACKUP_ROOT}/${year}/${month}/${db_name}" -name "*.tgz" 2>/dev/null | head -5)
                if [ -n "$found_files" ]; then
                    print_message $YELLOW "当前数据库目录下的备份文件:"
                    echo "$found_files"
                fi
            fi
            
            error_exit "备份文件不存在，无法继续恢复操作"
        fi
    fi
    
    # 检查文件权限
    if [ ! -r "$backup_file" ]; then
        print_message $RED "无法读取备份文件，权限不足: $backup_file"
        ls -la "$backup_file"
        error_exit "请确保运行脚本的用户有权限读取该文件"
    fi
    
    # 检查文件大小是否为0
    local file_size=$(stat -f %z "$backup_file" 2>/dev/null || stat -c %s "$backup_file" 2>/dev/null || echo "未知")
    if [ "$file_size" = "0" ]; then
        print_message $RED "警告: 备份文件大小为0字节，可能不包含数据"
    fi
    
    print_message $GREEN "成功找到备份文件: $backup_file (大小: $file_size 字节)"
    
    # 直接设置全局变量，不再使用引用
    print_verbose "设置备份文件路径: $backup_file"
    FOUND_BACKUP_FILE="$backup_file"
}

# 执行备份前备份
do_pre_restore_backup() {
    local db_name=$1
    
    if [ "$PRE_RESTORE_BACKUP" != "true" ]; then
        print_verbose "跳过恢复前备份"
        return 0
    fi
    
    print_message $BLUE "执行恢复前备份..."
    
    # 确保备份目录存在
    if [ ! -d "$PRE_RESTORE_BACKUP_DIR" ]; then
        mkdir -p "$PRE_RESTORE_BACKUP_DIR" || {
            print_message $RED "无法创建恢复前备份目录: $PRE_RESTORE_BACKUP_DIR"
            return 1
        }
    fi
    
    # 创建备份文件名（时间戳格式）
    local timestamp=$(date '+%Y%m%d_%H%M%S')
    local backup_file="${PRE_RESTORE_BACKUP_DIR}/${db_name}_pre_restore_${timestamp}.sql"
    
    # 创建临时配置文件
    local mysql_config_file="/tmp/mysql_pre_restore_config_$$.cnf"
    cat > "${mysql_config_file}" << EOF
[client]
user=${DB_USER}
password=${DB_PASSWORD}
host=${DB_HOST}
port=${DB_PORT}
EOF
    chmod 600 "${mysql_config_file}"
    
    # 执行备份
    if [ -n "$db_name" ]; then
        print_message $BLUE "备份数据库: $db_name"
        ${MYSQLDUMP_CMD} --defaults-extra-file=${mysql_config_file} \
            --add-drop-table --add-drop-database --create-options \
            --triggers --routines --events --single-transaction \
            "$db_name" > "$backup_file" 2>> "$LOG_FILE"
    else
        print_message $BLUE "备份所有数据库"
        ${MYSQLDUMP_CMD} --defaults-extra-file=${mysql_config_file} \
            --add-drop-table --add-drop-database --create-options \
            --triggers --routines --events --single-transaction \
            --all-databases > "$backup_file" 2>> "$LOG_FILE"
    fi
    
    local status=$?
    rm -f "${mysql_config_file}"
    
    if [ $status -ne 0 ]; then
        print_message $RED "恢复前备份失败，查看日志: $LOG_FILE"
        return 1
    fi
    
    # 压缩备份
    gzip "$backup_file"
    
    print_message $GREEN "恢复前备份完成: ${backup_file}.gz"
    return 0
}

# 提取备份文件
extract_backup() {
    local backup_file=$1
    local temp_dir=$2
    
    print_message $BLUE "解压备份文件: $backup_file"
    print_verbose "临时目录: $temp_dir"
    
    # 检查备份文件是否存在
    if [ ! -f "$backup_file" ]; then
        error_exit "备份文件不存在: $backup_file"
    fi
    
    # 确保临时目录存在
    mkdir -p "$temp_dir" || error_exit "无法创建临时目录: $temp_dir"
    
    # 使用完整路径进行调试
    print_verbose "执行解压命令: tar -xzf \"$backup_file\" -C \"$temp_dir\""
    
    # 解压文件
    tar -xzf "$backup_file" -C "$temp_dir" 2>> "$LOG_FILE"
    
    if [ $? -ne 0 ]; then
        local error_log=$(cat "$LOG_FILE" | tail -5)
        error_exit "无法解压备份文件，详细错误信息:\n$error_log\n尝试手动解压: tar -xzf \"$backup_file\" -C \"$temp_dir\""
    fi
    
    # 查找解压后的SQL文件
    print_verbose "查找SQL文件: find \"$temp_dir\" -name \"*.sql\""
    local sql_file=$(find "$temp_dir" -type f -name "*.sql" | head -1)
    
    if [ -z "$sql_file" ]; then
        # 如果找不到SQL文件，列出解压目录内容以便调试
        print_message $RED "在备份中找不到SQL文件。临时目录内容:"
        find "$temp_dir" -type f | sort
        error_exit "在备份中找不到SQL文件。备份格式可能不正确。"
    fi
    
    # 将找到的SQL文件路径设置为全局变量
    FOUND_SQL_FILE="$sql_file"
    print_verbose "设置SQL文件路径: $sql_file"
    
    print_message $GREEN "备份文件解压成功: $sql_file"
}

# 执行数据库恢复
perform_restore() {
    local sql_file=$1
    local db_name=$2
    
    print_message $YELLOW "开始恢复数据库..."
    
    # 确认恢复操作
    print_message $RED "警告: 此操作将覆盖数据库中的现有数据!"
    echo -e "是否继续恢复操作？(y/n) " >&2
    read -n 1 -r
    echo >&2
    if [[ ! $REPLY =~ ^[Yy]$ ]]; then
        print_message $YELLOW "已取消恢复操作"
        return 1
    fi
    
    # 恢复数据
    print_message $BLUE "正在恢复数据，请稍候..."
    
    # 为避免命令行密码安全警告，使用--defaults-extra-file选项
    local mysql_config_file="/tmp/mysql_restore_config_$$.cnf"
    cat > "${mysql_config_file}" << EOF
[client]
user=${DB_USER}
password=${DB_PASSWORD}
host=${DB_HOST}
port=${DB_PORT}
EOF
    chmod 600 "${mysql_config_file}"
    
    # 如果指定了数据库，先创建并使用该数据库
    if [ -n "$db_name" ]; then
        # 在恢复前执行备份
        do_pre_restore_backup "$db_name"
        
        # 创建数据库（如果不存在）
        ${MYSQL_CMD} --defaults-extra-file=${mysql_config_file} -e "CREATE DATABASE IF NOT EXISTS \`${db_name}\`;" 2>> ${LOG_FILE}
        
        # 使用指定的数据库
        ${MYSQL_CMD} --defaults-extra-file=${mysql_config_file} \
            --database=${db_name} < ${sql_file} 2>> ${LOG_FILE}
    else
        error_exit "必须指定要恢复的数据库名称。使用 --db=NAME 参数。"
    fi
    
    local status=$?
    
    # 删除临时配置文件
    rm -f "${mysql_config_file}"
    
    if [ $status -ne 0 ]; then
        print_message $RED "恢复失败，查看错误日志："
        cat "${LOG_FILE}" >&2
        return 1
    fi
    
    print_message $GREEN "数据库恢复成功完成！"
    return 0
}

# 验证恢复结果
verify_restore_result() {
    if [ "$VERIFY_RESTORE" != "true" ]; then
        print_verbose "跳过恢复验证"
        return 0
    fi
    
    print_message $BLUE "正在验证恢复结果..."
    
    # 简单连接测试
    ${MYSQL_CMD} --user=${DB_USER} --password=${DB_PASSWORD} \
        --host=${DB_HOST} --port=${DB_PORT} \
        -e "SELECT 'Restore verification successful!' AS Status;" > /dev/null 2>> ${LOG_FILE}
    
    if [ $? -ne 0 ]; then
        print_message $RED "恢复验证失败，数据库无法连接"
        return 1
    fi
    
    print_message $GREEN "恢复验证成功"
    return 0
}

# 清理临时文件
cleanup() {
    local temp_dir=$1
    
    if [ -d "$temp_dir" ]; then
        print_verbose "清理临时文件..."
        rm -rf "$temp_dir"
    fi
}

# 解析命令行参数
parse_args() {
    # 初始化变量
    YEAR=""
    MONTH=""
    DAY=""
    RESTORE_DB=""
    
    while [[ "$#" -gt 0 ]]; do
        case $1 in
            --config)
                create_default_config
                exit 0
                ;;
            --verbose)
                VERBOSE=true
                shift
                ;;
            --skip-verify)
                VERIFY_RESTORE=false
                shift
                ;;
            --db=*)
                RESTORE_DB="${1#*=}"
                shift
                ;;
            --db)
                # 处理 --db 后面跟空格再跟值的情况
                if [[ "$2" != "" && "$2" != --* ]]; then
                    RESTORE_DB="$2"
                    shift 2
                else
                    error_exit "参数 --db 需要一个值"
                fi
                ;;
            -h|--help)
                show_usage
                ;;
            *)
                # 检查是否是日期参数
                if [ -z "$YEAR" ]; then
                    YEAR=$1
                elif [ -z "$MONTH" ]; then
                    MONTH=$1
                elif [ -z "$DAY" ]; then
                    DAY=$1
                else
                    print_message $RED "未知参数: $1"
                    show_usage
                fi
                shift
                ;;
        esac
    done
    
    # 验证日期参数
    if [ -z "$YEAR" ] || [ -z "$MONTH" ] || [ -z "$DAY" ]; then
        print_message $RED "错误: 缺少必要的日期参数"
        show_usage
    fi
}

# 主程序
main() {
    print_message $GREEN "=== MySQL 数据库恢复工具 ==="
    
    # 解析命令行参数
    parse_args "$@"
    
    # 读取配置
    read_config
    
    # 检查是否指定了数据库名称
    if [ -z "$RESTORE_DB" ]; then
        error_exit "必须指定要恢复的数据库名称。使用 --db=NAME 参数。"
    fi
    
    # 验证输入
    validate_input "$YEAR" "$MONTH" "$DAY"
    
    # 重置全局变量
    FOUND_BACKUP_FILE=""
    FOUND_SQL_FILE=""
    
    # 查找备份文件 - 传递数据库名称参数
    find_backup_file "$YEAR" "$MONTH" "$DAY" "$RESTORE_DB"
    
    # 使用全局变量检查备份文件
    if [ -z "$FOUND_BACKUP_FILE" ] || [ ! -f "$FOUND_BACKUP_FILE" ]; then
        print_message $RED "无法找到有效的备份文件路径"
        print_verbose "FOUND_BACKUP_FILE值: \"$FOUND_BACKUP_FILE\""
        error_exit "获取备份文件路径失败"
    fi
    
    # 将找到的备份文件路径复制到局部变量
    local backup_file="$FOUND_BACKUP_FILE"
    
    print_verbose "找到的备份文件: $backup_file"
    print_verbose "文件存在检查: [ -f \"$backup_file\" ] = $([ -f "$backup_file" ] && echo "true" || echo "false")"
    
    # 恢复前备份
    if [ "$PRE_RESTORE_BACKUP" = "true" ]; then
        do_pre_restore_backup "$RESTORE_DB"
    fi
    
    # 使用配置文件中的临时目录或默认值
    local temp_dir="${TEMP_EXTRACT_DIR:-/tmp}/mysql_restore_$$"
    
    # 确保临时目录不存在（避免之前的残留文件）
    if [ -d "$temp_dir" ]; then
        rm -rf "$temp_dir"
    fi
    
    mkdir -p "$temp_dir" || error_exit "无法创建临时目录: $temp_dir"
    
    print_verbose "已创建临时目录: $temp_dir"
    print_verbose "准备解压文件: $backup_file -> $temp_dir"
    
    # 提取备份 - 不再使用命名引用
    extract_backup "$backup_file" "$temp_dir"
    
    # 检查FOUND_SQL_FILE是否为空
    if [ -z "$FOUND_SQL_FILE" ] || [ ! -f "$FOUND_SQL_FILE" ]; then
        print_message $RED "无法找到有效的SQL文件"
        print_verbose "FOUND_SQL_FILE值: \"$FOUND_SQL_FILE\""
        error_exit "获取SQL文件路径失败"
    fi
    
    # 将SQL文件路径复制到本地变量
    local sql_file="$FOUND_SQL_FILE"
    
    print_verbose "找到的SQL文件: $sql_file"
    print_verbose "文件存在检查: [ -f \"$sql_file\" ] = $([ -f "$sql_file" ] && echo "true" || echo "false")"
    
    # 执行恢复
    if perform_restore "$sql_file" "$RESTORE_DB"; then
        # 验证恢复结果
        if [ "$VERIFY_RESTORE" = true ]; then
            verify_restore_result "$RESTORE_DB"
        fi
        
        print_message $GREEN "数据库恢复过程已完成"
    else
        print_message $RED "数据库恢复失败"
        cleanup "$temp_dir"
        exit 1
    fi
    
    # 清理
    cleanup "$temp_dir"
    
    print_message $GREEN "恢复操作完成"
}

# 执行主程序
main "$@"