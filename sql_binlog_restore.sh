#!/bin/bash

# MySQL binlog 恢复脚本
# 用于在全量备份恢复后，通过 binlog 进行增量恢复
# 兼容 MySQL 5.7

# =================== 配置部分 ===================
# 数据库配置
DB_USER="your_username"
DB_PASSWORD="your_password"
DB_HOST="localhost"
DB_PORT="3306"
DB_NAME="your_database"

# Binlog 配置
BINLOG_DIR="/var/lib/mysql"  # MySQL binlog 文件目录
MYSQL_CMD="mysql"            # MySQL 客户端命令
MYSQLBINLOG_CMD="mysqlbinlog"  # mysqlbinlog 命令

# 颜色定义
GREEN='\033[0;32m'
RED='\033[0;31m'
YELLOW='\033[0;33m'
BLUE='\033[0;34m'
NC='\033[0m' # No Color

# =================== 函数定义 ===================

# 打印带颜色的消息
print_message() {
    local color=$1
    local message=$2
    echo -e "${color}${message}${NC}" >&2
}

# 显示使用方法
show_usage() {
    print_message $YELLOW "使用方法: $0 <起始时间> <结束时间> [binlog文件列表]"
    print_message $YELLOW "时间格式: 'YYYY-MM-DD HH:MM:SS'"
    print_message $YELLOW "示例: $0 '2024-03-15 00:00:00' '2024-03-15 23:59:59'"
    print_message $YELLOW "示例: $0 '2024-03-15 00:00:00' '2024-03-15 23:59:59' mysql-bin.000001 mysql-bin.000002"
    exit 1
}

# 验证输入参数
validate_input() {
    # 检查时间格式
    local date_regex="^[0-9]{4}-[0-9]{2}-[0-9]{2} [0-9]{2}:[0-9]{2}:[0-9]{2}$"
    if [[ ! "$1" =~ $date_regex ]] || [[ ! "$2" =~ $date_regex ]]; then
        print_message $RED "错误: 时间格式不正确，应为 'YYYY-MM-DD HH:MM:SS'"
        show_usage
    fi
    
    # 检查起始时间是否早于结束时间
    local start_ts=$(date -d "$1" +%s 2>/dev/null)
    local end_ts=$(date -d "$2" +%s 2>/dev/null)
    
    # 如果 date 命令失败（例如在 macOS 上），尝试使用其他方法
    if [ $? -ne 0 ]; then
        # 尝试使用 macOS 的 date 命令格式
        if command -v gdate &>/dev/null; then
            # 如果有 GNU date (gdate)
            start_ts=$(gdate -d "$1" +%s)
            end_ts=$(gdate -d "$2" +%s)
        else
            # 简单比较字符串
            if [[ "$1" > "$2" ]]; then
                print_message $RED "错误: 起始时间必须早于结束时间"
                exit 1
            fi
            return
        fi
    fi
    
    if [ $start_ts -ge $end_ts ]; then
        print_message $RED "错误: 起始时间必须早于结束时间"
        exit 1
    fi
}

# 检查必要的命令
check_commands() {
    local commands=("${MYSQL_CMD}" "${MYSQLBINLOG_CMD}")
    for cmd in "${commands[@]}"; do
        if ! command -v "$cmd" >/dev/null 2>&1; then
            print_message $RED "错误: 命令 '$cmd' 未找到，请安装后重试。"
            exit 1
        fi
    done
}

# 测试数据库连接
test_db_connection() {
    print_message $BLUE "测试数据库连接..."
    ${MYSQL_CMD} --user=${DB_USER} --password=${DB_PASSWORD} \
        --host=${DB_HOST} --port=${DB_PORT} \
        -e "SELECT 1;" &>/dev/null
    
    if [ $? -ne 0 ]; then
        print_message $RED "错误: 无法连接到数据库，请检查配置。"
        print_message $YELLOW "提示: 检查用户名、密码、主机和端口是否正确。"
        exit 1
    fi
    
    print_message $GREEN "数据库连接成功！"
}

# 获取 binlog 文件列表
get_binlog_files() {
    local start_time="$1"
    local end_time="$2"
    shift 2
    
    # 如果提供了 binlog 文件列表，则使用它
    if [ $# -gt 0 ]; then
        print_message $BLUE "使用指定的 binlog 文件列表: $@"
        echo "$@"
        return
    fi
    
    # 否则，获取 MySQL 服务器上的 binlog 文件列表
    print_message $BLUE "从数据库获取 binlog 文件列表..."
    local binlog_files=$(${MYSQL_CMD} --user=${DB_USER} --password=${DB_PASSWORD} \
        --host=${DB_HOST} --port=${DB_PORT} \
        -e "SHOW BINARY LOGS;" 2>/dev/null | grep -v "Log_name" | awk '{print $1}')
    
    if [ -z "${binlog_files}" ]; then
        print_message $RED "错误: 无法获取 binlog 文件列表"
        print_message $YELLOW "可能的原因:"
        print_message $YELLOW "1. 二进制日志未启用"
        print_message $YELLOW "2. 没有足够的权限查看二进制日志"
        print_message $YELLOW "3. 数据库连接问题"
        print_message $YELLOW "建议: 手动指定 binlog 文件列表"
        exit 1
    fi
    
    print_message $GREEN "成功获取 binlog 文件列表: ${binlog_files}"
    echo "${binlog_files}"
}

# 执行 binlog 恢复
do_binlog_restore() {
    local start_time="$1"
    local end_time="$2"
    shift 2
    local binlog_files=("$@")
    
    print_message $GREEN "开始从 binlog 恢复数据..."
    print_message $BLUE "时间范围: ${start_time} 到 ${end_time}"
    print_message $BLUE "使用的 binlog 文件: ${binlog_files[*]}"
    
    # 创建临时目录
    local temp_dir="/tmp/mysql_binlog_restore_$$"
    mkdir -p "${temp_dir}"
    
    # 创建恢复 SQL 文件
    local restore_sql="${temp_dir}/restore.sql"
    
    print_message $BLUE "正在从 binlog 提取 SQL 语句..."
    
    # 处理每个 binlog 文件 - 适配 MySQL 5.7
    local processed_files=0
    for binlog_file in "${binlog_files[@]}"; do
        local full_path=""
        
        # 检查是否为绝对路径
        if [[ "${binlog_file}" == /* ]]; then
            full_path="${binlog_file}"
        else
            full_path="${BINLOG_DIR}/${binlog_file}"
        fi
        
        # 检查文件是否存在
        if [ ! -f "${full_path}" ]; then
            print_message $YELLOW "警告: binlog 文件不存在: ${full_path}"
            continue
        fi
        
        print_message $BLUE "处理 binlog 文件: ${binlog_file}"
        
        # 使用 mysqlbinlog 提取 SQL 语句 - MySQL 5.7 参数
        ${MYSQLBINLOG_CMD} \
            --start-datetime="${start_time}" \
            --stop-datetime="${end_time}" \
            --database=${DB_NAME} \
            --verbose \
            "${full_path}" >> "${restore_sql}" 2>/dev/null
        
        if [ $? -eq 0 ]; then
            print_message $GREEN "成功处理 binlog 文件: ${binlog_file}"
            processed_files=$((processed_files + 1))
        else
            print_message $YELLOW "警告: 处理 binlog 文件时出错: ${binlog_file}"
        fi
    done
    
    if [ $processed_files -eq 0 ]; then
        print_message $RED "错误: 所有 binlog 文件处理失败"
        rm -rf "${temp_dir}"
        exit 1
    fi
    
    # 检查提取的 SQL 是否为空
    if [ ! -s "${restore_sql}" ]; then
        print_message $YELLOW "警告: 在指定的时间范围内没有找到任何操作"
        
        # 询问是否保留 SQL 文件
        echo -e "是否保留空的 SQL 文件？(y/n) " >&2
        read -n 1 -r
        echo >&2
        if [[ $REPLY =~ ^[Yy]$ ]]; then
            print_message $BLUE "SQL 文件已保存在: ${restore_sql}"
            print_message $BLUE "临时目录不会被删除: ${temp_dir}"
        else
            rm -rf "${temp_dir}"
        fi
        
        exit 0
    fi
    
    # 显示 SQL 文件信息
    local sql_size=$(du -h "${restore_sql}" | cut -f1)
    local sql_lines=$(wc -l < "${restore_sql}")
    print_message $GREEN "已从 binlog 提取 SQL 语句:"
    print_message $BLUE "- SQL 文件大小: ${sql_size}"
    print_message $BLUE "- SQL 语句行数: ${sql_lines}"
    
    # 询问是否查看 SQL 文件预览
    echo -e "是否查看 SQL 文件预览？(y/n) " >&2
    read -n 1 -r
    echo >&2
    if [[ $REPLY =~ ^[Yy]$ ]]; then
        print_message $BLUE "SQL 文件预览 (前 10 行):"
        head -n 10 "${restore_sql}" | sed 's/^/  /'
        print_message $BLUE "SQL 文件预览 (后 10 行):"
        tail -n 10 "${restore_sql}" | sed 's/^/  /'
    fi
    
    # 询问是否保存 SQL 文件副本
    echo -e "是否保存 SQL 文件副本到当前目录？(y/n) " >&2
    read -n 1 -r
    echo >&2
    if [[ $REPLY =~ ^[Yy]$ ]]; then
        local save_file="binlog_restore_$(date +%Y%m%d%H%M%S).sql"
        cp "${restore_sql}" "${save_file}"
        print_message $GREEN "SQL 文件副本已保存到: ${save_file}"
    fi
    
    # 确认是否执行恢复
    print_message $YELLOW "准备执行恢复操作，这将修改数据库 ${DB_NAME} 的数据。"
    echo -e "是否继续执行恢复操作？(y/n) " >&2
    read -n 1 -r
    echo >&2
    
    if [[ ! $REPLY =~ ^[Yy]$ ]]; then
        print_message $YELLOW "已取消恢复操作。"
        print_message $BLUE "提取的 SQL 文件保存在: ${restore_sql}"
        print_message $BLUE "您可以手动检查并执行该文件。"
        exit 0
    fi
    
    # 执行恢复 - 适配 MySQL 5.7
    print_message $GREEN "正在执行恢复操作..."
    ${MYSQL_CMD} --user=${DB_USER} --password=${DB_PASSWORD} \
        --host=${DB_HOST} --port=${DB_PORT} \
        ${DB_NAME} < "${restore_sql}" 2>/dev/null
    
    if [ $? -eq 0 ]; then
        print_message $GREEN "binlog 恢复成功！"
        
        # 询问是否保留临时文件
        echo -e "是否保留临时文件？(y/n) " >&2
        read -n 1 -r
        echo >&2
        if [[ ! $REPLY =~ ^[Yy]$ ]]; then
            rm -rf "${temp_dir}"
            print_message $BLUE "临时文件已删除。"
        else
            print_message $BLUE "临时文件保留在: ${temp_dir}"
        fi
    else
        print_message $RED "binlog 恢复失败！"
        print_message $YELLOW "提取的 SQL 文件保存在: ${restore_sql}"
        print_message $YELLOW "您可以手动检查并执行该文件。"
        exit 1
    fi
}

# =================== 主程序 ===================
main() {
    print_message $GREEN "=== MySQL Binlog 恢复工具 (MySQL 5.7 兼容) ==="
    
    # 检查参数
    if [ $# -lt 2 ]; then
        show_usage
    fi
    
    # 获取起始时间和结束时间
    local start_time="$1"
    local end_time="$2"
    shift 2
    
    # 验证输入
    validate_input "${start_time}" "${end_time}"
    
    # 检查命令
    check_commands
    
    # 测试数据库连接
    test_db_connection
    
    # 获取 binlog 文件列表
    local binlog_files=($(get_binlog_files "${start_time}" "${end_time}" "$@"))
    
    # 执行 binlog 恢复
    do_binlog_restore "${start_time}" "${end_time}" "${binlog_files[@]}"
    
    print_message $GREEN "=== MySQL Binlog 恢复完成 ==="
}

# 执行主程序
main "$@"
