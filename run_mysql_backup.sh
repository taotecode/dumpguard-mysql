#!/bin/bash

# MySQL 备份恢复启动脚本
# 使用mysqldump进行数据库备份与恢复

# 脚本目录
SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"

# 日志文件
LOG_FILE="${SCRIPT_DIR}/mysql_backup.log"

# 颜色定义
GREEN='\033[0;32m'
RED='\033[0;31m'
YELLOW='\033[0;33m'
BLUE='\033[0;34m'
NC='\033[0m' # No Color

# 打印带颜色的消息并记录日志
print_message() {
    local color=$1
    local message=$2
    echo -e "${color}${message}${NC}" >&2
    echo "$(date '+%Y-%m-%d %H:%M:%S') - ${message}" >> "${LOG_FILE}"
}

# 检查脚本是否存在
check_script_exists() {
    local script_path="$1"
    local script_name="$2"
    
    if [ ! -f "${script_path}" ]; then
        print_message $RED "错误: ${script_name}脚本不存在: ${script_path}"
        return 1
    fi
    
    return 0
}

# 显示使用方法
show_usage() {
    print_message $YELLOW "使用方法: $0 [选项]"
    print_message $YELLOW "选项:"
    print_message $YELLOW "  --backup      执行数据库备份"
    print_message $YELLOW "    --db=NAME   指定要备份的数据库名称 (可选)"
    print_message $YELLOW "  --restore     执行数据库恢复"
    print_message $YELLOW "    --db=NAME   指定要恢复的数据库名称 (必需)"
    print_message $YELLOW "  --binlog      执行 binlog 恢复"
    print_message $YELLOW "  --list        列出所有备份"
    print_message $YELLOW "    --db=NAME   指定要列出的数据库备份 (可选)"
    print_message $YELLOW "  --config      创建或更新配置文件"
    print_message $YELLOW "  --test        运行测试环境"
    print_message $YELLOW "  --log         查看日志文件"
    print_message $YELLOW "  -h, --help    显示此帮助信息"
    exit 1
}

# 创建或更新配置文件
create_config() {
    print_message $GREEN "创建或更新配置文件..."
    
    # 创建备份配置文件
    "${SCRIPT_DIR}/sql_backups.sh" --config
    local backup_status=$?
    
    # 创建恢复配置文件
    if check_script_exists "${SCRIPT_DIR}/sql_restore.sh" "恢复"; then
        "${SCRIPT_DIR}/sql_restore.sh" --config 2>/dev/null || print_message $YELLOW "恢复配置更新跳过"
    fi
    
    # 创建 binlog 恢复配置文件
    if check_script_exists "${SCRIPT_DIR}/sql_binlog_restore.sh" "Binlog恢复"; then
        "${SCRIPT_DIR}/sql_binlog_restore.sh" --config 2>/dev/null || print_message $YELLOW "Binlog恢复配置更新跳过"
    fi
    
    if [ $backup_status -eq 0 ]; then
        print_message $GREEN "配置文件创建完成"
    else
        print_message $RED "配置文件创建部分失败，请检查错误信息"
    fi
}

# 执行备份
do_backup() {
    print_message $GREEN "执行 MySQL 备份..."
    "${SCRIPT_DIR}/sql_backups.sh" "$@"
    local status=$?
    
    if [ $status -eq 0 ]; then
        print_message $GREEN "备份操作完成"
    else
        print_message $RED "备份操作失败，返回代码: $status"
    fi
    
    return $status
}

# 验证日期格式
validate_date() {
    local year=$1
    local month=$2
    local day=$3
    
    # 验证输入
    if [[ ! "$year" =~ ^[0-9]{4}$ ]] || [[ ! "$month" =~ ^[0-9]{2}$ ]] || [[ ! "$day" =~ ^[0-9]{2}$ ]]; then
        return 1
    fi
    
    # 验证日期有效性（简单验证）
    if [ "$month" -lt 1 ] || [ "$month" -gt 12 ]; then
        return 1
    fi
    
    local max_day=31
    if [ "$month" -eq 4 ] || [ "$month" -eq 6 ] || [ "$month" -eq 9 ] || [ "$month" -eq 11 ]; then
        max_day=30
    elif [ "$month" -eq 2 ]; then
        # 简单的闰年规则
        if (( year % 400 == 0 || ( year % 4 == 0 && year % 100 != 0 ) )); then
            max_day=29
        else
            max_day=28
        fi
    fi
    
    if [ "$day" -lt 1 ] || [ "$day" -gt "$max_day" ]; then
        return 1
    fi
    
    return 0
}

# 执行恢复
do_restore() {
    local db_name=""
    
    # 解析参数
    while [[ "$#" -gt 0 ]]; do
        case $1 in
            --db=*)
                db_name="${1#*=}"
                shift
                ;;
            *)
                shift
                ;;
        esac
    done
    
    if ! check_script_exists "${SCRIPT_DIR}/sql_restore.sh" "恢复"; then
        return 1
    fi
    
    # 检查是否提供了数据库名称
    if [ -z "$db_name" ]; then
        print_message $RED "错误: 必须指定要恢复的数据库名称"
        print_message $YELLOW "使用 --db=NAME 参数指定数据库名称"
        return 1
    fi
    
    print_message $GREEN "执行 MySQL 恢复..."
    
    # 获取用户输入的日期
    local year=""
    local month=""
    local day=""
    
    while true; do
        print_message $BLUE "请输入要恢复的备份日期:"
        echo -e "年份 (YYYY): " >&2
        read year
        echo -e "月份 (MM): " >&2
        read month
        echo -e "日期 (DD): " >&2
        read day
        
        # 验证输入
        if validate_date "$year" "$month" "$day"; then
            break
        else
            print_message $RED "错误: 日期格式不正确或日期无效"
            echo -e "是否重新输入？(y/n): " >&2
            read -n 1 -r
            echo >&2
            if [[ ! $REPLY =~ ^[Yy]$ ]]; then
                print_message $YELLOW "已取消恢复操作"
                return 1
            fi
        fi
    done
    
    # 执行恢复 - 使用--db参数调用sql_restore.sh脚本
    "${SCRIPT_DIR}/sql_restore.sh" --db="${db_name}" "${year}" "${month}" "${day}"
    
    local status=$?
    
    if [ $status -eq 0 ]; then
        print_message $GREEN "恢复操作完成"
    else
        print_message $RED "恢复操作失败，返回代码: $status"
    fi
    
    return $status
}

# 验证时间格式
validate_datetime() {
    local datetime="$1"
    local date_regex="^[0-9]{4}-[0-9]{2}-[0-9]{2} [0-9]{2}:[0-9]{2}:[0-9]{2}$"
    
    if [[ ! "$datetime" =~ $date_regex ]]; then
        return 1
    fi
    
    # 分解日期和时间
    local year=$(echo "$datetime" | cut -d'-' -f1)
    local month=$(echo "$datetime" | cut -d'-' -f2)
    local day=$(echo "$datetime" | cut -d'-' -f3 | cut -d' ' -f1)
    local hour=$(echo "$datetime" | cut -d' ' -f2 | cut -d':' -f1)
    local minute=$(echo "$datetime" | cut -d':' -f2)
    local second=$(echo "$datetime" | cut -d':' -f3)
    
    # 验证日期有效性
    if ! validate_date "$year" "$month" "$day"; then
        return 1
    fi
    
    # 验证时间有效性
    if [ "$hour" -lt 0 ] || [ "$hour" -gt 23 ] || [ "$minute" -lt 0 ] || [ "$minute" -gt 59 ] || [ "$second" -lt 0 ] || [ "$second" -gt 59 ]; then
        return 1
    fi
    
    return 0
}

# 执行 binlog 恢复
do_binlog_restore() {
    if ! check_script_exists "${SCRIPT_DIR}/sql_binlog_restore.sh" "Binlog恢复"; then
        return 1
    fi
    
    print_message $GREEN "执行 MySQL binlog 恢复..."
    
    # 获取用户输入的时间范围
    local start_time=""
    local end_time=""
    
    while true; do
        print_message $BLUE "请输入要恢复的时间范围:"
        echo -e "起始时间 (YYYY-MM-DD HH:MM:SS): " >&2
        read start_time
        echo -e "结束时间 (YYYY-MM-DD HH:MM:SS): " >&2
        read end_time
        
        # 验证输入
        local valid_start=0
        local valid_end=0
        validate_datetime "$start_time" && valid_start=1
        validate_datetime "$end_time" && valid_end=1
        
        if [ $valid_start -eq 1 ] && [ $valid_end -eq 1 ]; then
            # 检查起始时间是否早于结束时间
            if [[ "$start_time" > "$end_time" ]]; then
                print_message $RED "错误: 起始时间必须早于结束时间"
                valid_start=0
            else
                break
            fi
        else
            print_message $RED "错误: 时间格式不正确，应为 'YYYY-MM-DD HH:MM:SS'"
        fi
        
        echo -e "是否重新输入？(y/n): " >&2
        read -n 1 -r
        echo >&2
        if [[ ! $REPLY =~ ^[Yy]$ ]]; then
            print_message $YELLOW "已取消binlog恢复操作"
            return 1
        fi
    done
    
    # 执行 binlog 恢复
    "${SCRIPT_DIR}/sql_binlog_restore.sh" "${start_time}" "${end_time}"
    local status=$?
    
    if [ $status -eq 0 ]; then
        print_message $GREEN "Binlog恢复操作完成"
    else
        print_message $RED "Binlog恢复操作失败，返回代码: $status"
    fi
    
    return $status
}

# 列出所有备份
list_backups() {
    local list_script="${SCRIPT_DIR}/sql_list_backups.sh"
    local db_name=""
    
    # 解析参数
    while [[ "$#" -gt 0 ]]; do
        case $1 in
            --db=*)
                db_name="${1#*=}"
                shift
                ;;
            *)
                shift
                ;;
        esac
    done
    
    if ! check_script_exists "$list_script" "列出备份"; then
        return 1
    fi
    
    print_message $GREEN "列出 MySQL 备份..."
    
    # 如果指定了数据库名称，则传递给列表脚本
    if [ -n "$db_name" ]; then
        "$list_script" --db "$db_name"
    else
        "$list_script"
    fi
    
    return $?
}

# 查看日志文件
view_log() {
    if [ ! -f "${LOG_FILE}" ]; then
        print_message $YELLOW "日志文件不存在: ${LOG_FILE}"
        return 1
    fi
    
    print_message $GREEN "查看日志文件..."
    less -r "${LOG_FILE}" || cat "${LOG_FILE}"
    return 0
}

# 运行测试环境
run_test() {
    local test_script="${SCRIPT_DIR}/test/run_tests.sh"
    
    if ! check_script_exists "$test_script" "测试"; then
        return 1
    fi
    
    print_message $GREEN "运行 MySQL 备份恢复测试环境..."
    "$test_script" "$@"
    local status=$?
    
    if [ $status -eq 0 ]; then
        print_message $GREEN "测试完成"
    else
        print_message $RED "测试失败，返回代码: $status"
    fi
    
    return $status
}

# 主程序
main() {
    print_message $GREEN "=== MySQL 备份恢复工具 ==="
    
    # 如果没有参数，显示使用方法
    if [ $# -eq 0 ]; then
        show_usage
    fi
    
    # 解析命令行参数
    local DB_NAME=""
    
    while [[ "$#" -gt 0 ]]; do
        case $1 in
            --backup)
                shift
                # 检查是否指定了数据库
                while [[ "$#" -gt 0 ]]; do
                    case $1 in
                        --db=*)
                            DB_NAME="${1#*=}"
                            shift
                            ;;
                        *)
                            break
                            ;;
                    esac
                done
                if [ -n "$DB_NAME" ]; then
                    do_backup "--db=$DB_NAME" "$@"
                else
                    do_backup "$@"
                fi
                exit $?
                ;;
            --restore)
                shift
                # 检查是否指定了数据库
                while [[ "$#" -gt 0 ]]; do
                    case $1 in
                        --db=*)
                            DB_NAME="${1#*=}"
                            shift
                            ;;
                        *)
                            break
                            ;;
                    esac
                done
                if [ -n "$DB_NAME" ]; then
                    do_restore "--db=$DB_NAME"
                else
                    do_restore
                fi
                exit $?
                ;;
            --binlog)
                do_binlog_restore
                exit $?
                ;;
            --list)
                shift
                # 检查是否指定了数据库
                while [[ "$#" -gt 0 ]]; do
                    case $1 in
                        --db=*)
                            DB_NAME="${1#*=}"
                            shift
                            ;;
                        *)
                            break
                            ;;
                    esac
                done
                if [ -n "$DB_NAME" ]; then
                    list_backups "--db=$DB_NAME"
                else
                    list_backups
                fi
                exit $?
                ;;
            --config)
                create_config
                exit $?
                ;;
            --log)
                view_log
                exit $?
                ;;
            --test)
                shift
                run_test "$@"
                exit $?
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

# 执行主程序
main "$@" 