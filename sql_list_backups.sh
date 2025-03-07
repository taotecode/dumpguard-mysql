#!/bin/bash

# MySQL备份列表显示脚本
# 用于展示通过mysqldump创建的MySQL数据库备份

# 脚本目录
SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"

# 配置文件路径
CONFIG_FILE="${SCRIPT_DIR}/config.ini"

# 备份目录配置
BACKUP_ROOT="/data/mysql_backups"

# 默认选项
SHOW_DETAILS=false      # 显示详细信息
SHOW_LATEST=0           # 显示最新的N个备份，0表示显示全部
FILTER_YEAR=""          # 按年份筛选
FILTER_MONTH=""         # 按月份筛选
FILTER_DB=""            # 按数据库名筛选
SORT_BY="date"          # 排序方式：date（日期）或 size（大小）
SORT_ORDER="desc"       # 排序顺序：desc（降序）或 asc（升序）

# 颜色定义
GREEN='\033[0;32m'
RED='\033[0;31m'
YELLOW='\033[0;33m'
BLUE='\033[0;34m'
BOLD='\033[1m'
NC='\033[0m' # No Color

# =================== 函数定义 ===================

# 打印带颜色的消息
print_message() {
    local color=$1
    local message=$2
    echo -e "${color}${message}${NC}" >&2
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
        print_message $YELLOW "配置文件不存在: ${CONFIG_FILE}"
        print_message $YELLOW "将使用默认配置"
        return
    fi
    
    # 读取备份配置
    local backup_root=$(get_config_value "backup" "BACKUP_ROOT")
    
    # 更新变量（如果配置文件中有设置）
    [ -n "$backup_root" ] && BACKUP_ROOT="$backup_root"
}

# 转换文件大小显示
convert_size() {
    local size=$1
    
    # 检查输入
    if [[ ! "$size" =~ ^[0-9]+$ ]]; then
        echo "0MB"
        return
    fi
    
    # 优先使用bc进行计算，如果不可用则使用awk
    if command -v bc &>/dev/null; then
        local gb=$(echo "scale=2; $size / 1024 / 1024 / 1024" | bc)
        local mb=$(echo "scale=2; $size / 1024 / 1024" | bc)
        
        if (( $(echo "$gb >= 1" | bc -l) )); then
            echo "${gb}GB"
        else
            echo "${mb}MB"
        fi
    else
        local gb=$(awk "BEGIN {printf \"%.2f\", $size / 1024 / 1024 / 1024}")
        local mb=$(awk "BEGIN {printf \"%.2f\", $size / 1024 / 1024}")
        
        if (( $(awk "BEGIN {print ($gb >= 1)}") )); then
            echo "${gb}GB"
        else
            echo "${mb}MB"
        fi
    fi
}

# 计算备份时间间隔
calculate_age() {
    local file_date="$1"
    local now=$(date +%s)
    local file_epoch=$(date -j -f "%Y-%m-%d %H:%M:%S" "$file_date" +%s 2>/dev/null)
    
    # 如果上面的命令失败（在Linux上），尝试其他日期格式
    if [ $? -ne 0 ]; then
        file_epoch=$(date -d "$file_date" +%s 2>/dev/null)
    fi
    
    local age_seconds=$((now - file_epoch))
    
    # 转换为可读格式
    if [ $age_seconds -lt 60 ]; then
        echo "${age_seconds}秒前"
    elif [ $age_seconds -lt 3600 ]; then
        echo "$((age_seconds / 60))分钟前"
    elif [ $age_seconds -lt 86400 ]; then
        echo "$((age_seconds / 3600))小时前"
    elif [ $age_seconds -lt 2592000 ]; then
        echo "$((age_seconds / 86400))天前"
    elif [ $age_seconds -lt 31536000 ]; then
        echo "$((age_seconds / 2592000))个月前"
    else
        echo "$((age_seconds / 31536000))年前"
    fi
}

# 检查备份完整性
check_backup_integrity() {
    local backup_file="$1"
    local temp_dir="/tmp/check_backup_$$"
    
    mkdir -p "${temp_dir}"
    tar tf "${backup_file}" &>/dev/null
    local status=$?
    rm -rf "${temp_dir}"
    
    return $status
}

# 显示使用方法
show_usage() {
    print_message $YELLOW "使用方法: $0 [选项]"
    print_message $YELLOW "选项:"
    print_message $YELLOW "  -d, --details     显示备份详细信息"
    print_message $YELLOW "  -l, --latest N    只显示最新的N个备份"
    print_message $YELLOW "  -y, --year YYYY   按年份筛选"
    print_message $YELLOW "  -m, --month MM    按月份筛选"
    print_message $YELLOW "  -b, --db NAME     按数据库名筛选"
    print_message $YELLOW "  -s, --sort TYPE   排序方式: date(默认), size"
    print_message $YELLOW "  -a, --asc         按升序排序(默认为降序)"
    print_message $YELLOW "  -c, --check       检查备份完整性"
    print_message $YELLOW "  -h, --help        显示此帮助信息"
    print_message $YELLOW "示例:"
    print_message $YELLOW "  $0 --year 2024 --month 03 --db mydb --details"
    print_message $YELLOW "  $0 --latest 5 --sort size"
    exit 1
}

# 解析命令行参数
parse_args() {
    CHECK_INTEGRITY=false
    
    while [[ "$#" -gt 0 ]]; do
        case $1 in
            -d|--details)
                SHOW_DETAILS=true
                shift
                ;;
            -l|--latest)
                if [[ "$2" =~ ^[0-9]+$ ]]; then
                    SHOW_LATEST=$2
                    shift 2
                else
                    print_message $RED "错误: --latest 需要一个数字参数"
                    show_usage
                fi
                ;;
            -y|--year)
                if [[ "$2" =~ ^[0-9]{4}$ ]]; then
                    FILTER_YEAR=$2
                    shift 2
                else
                    print_message $RED "错误: --year 需要一个四位数年份"
                    show_usage
                fi
                ;;
            -m|--month)
                if [[ "$2" =~ ^[0-9]{1,2}$ ]]; then
                    # 确保月份格式为两位数
                    if [ ${#2} -eq 1 ]; then
                        FILTER_MONTH="0$2"
                    else
                        FILTER_MONTH=$2
                    fi
                    shift 2
                else
                    print_message $RED "错误: --month 需要一个1-12的月份"
                    show_usage
                fi
                ;;
            -b|--db)
                if [ -n "$2" ]; then
                    FILTER_DB="$2"
                    shift 2
                else
                    print_message $RED "错误: --db 需要一个数据库名称"
                    show_usage
                fi
                ;;
            -s|--sort)
                if [ "$2" = "date" ] || [ "$2" = "size" ]; then
                    SORT_BY=$2
                    shift 2
                else
                    print_message $RED "错误: --sort 只能是 date 或 size"
                    show_usage
                fi
                ;;
            -a|--asc)
                SORT_ORDER="asc"
                shift
                ;;
            -c|--check)
                CHECK_INTEGRITY=true
                shift
                ;;
            -h|--help)
                show_usage
                ;;
            *)
                print_message $RED "未知选项: $1"
                show_usage
                ;;
        esac
    done
}

# 显示备份列表
show_backups() {
    local total_size=0
    local count=0
    local check_integrity=$1
    local backup_files=()
    local backup_info=()
    
    # 构建筛选路径
    local filter_path="${BACKUP_ROOT}"
    if [ -n "$FILTER_YEAR" ]; then
        filter_path="${filter_path}/${FILTER_YEAR}"
        if [ -n "$FILTER_MONTH" ]; then
            filter_path="${filter_path}/${FILTER_MONTH}"
            if [ -n "$FILTER_DB" ]; then
                filter_path="${filter_path}/${FILTER_DB}"
            fi
        fi
    fi
    
    # 如果指定的筛选路径不存在
    if [ ! -d "${filter_path}" ]; then
        print_message $RED "错误: 筛选的备份路径不存在: ${filter_path}"
        exit 1
    fi
    
    print_message $BLUE "搜索备份文件: ${filter_path}"
    
    # 收集备份文件信息
    while IFS= read -r file; do
        if [ -f "$file" ]; then  # 确保文件存在
            local size=0
            # 尝试不同方式获取文件大小
            if stat -f "%z" /dev/null &>/dev/null; then
                # macOS
                size=$(stat -f "%z" "$file" 2>/dev/null || echo "0")
            else
                # Linux
                size=$(stat -c "%s" "$file" 2>/dev/null || echo "0")
            fi
            
            local date_str=""
            # 尝试不同方式获取日期
            if stat -f "%Sm" /dev/null &>/dev/null; then
                # macOS
                date_str=$(stat -f "%Sm" -t "%Y-%m-%d %H:%M:%S" "$file" 2>/dev/null || echo "未知日期")
            else
                # Linux
                date_str=$(stat -c "%Y-%m-%d %H:%M:%S" "$file" 2>/dev/null || echo "未知日期")
            fi
            
            local date_epoch=0
            if [ "$date_str" != "未知日期" ]; then
                if date -j -f "%Y-%m-%d %H:%M:%S" "2000-01-01 00:00:00" +%s &>/dev/null; then
                    # macOS
                    date_epoch=$(date -j -f "%Y-%m-%d %H:%M:%S" "$date_str" +%s 2>/dev/null || echo "0")
                else
                    # Linux
                    date_epoch=$(date -d "$date_str" +%s 2>/dev/null || echo "0")
                fi
            fi
            
            # 提取数据库名称 - 从路径中提取
            local db_name=$(echo "$file" | grep -oE '/[0-9]{4}/[0-9]{2}/[^/]+/' | cut -d'/' -f4)
            if [ -z "$db_name" ]; then
                db_name="未知"
            fi
            
            local relative_path="${file#$BACKUP_ROOT/}"
            local validity="未检查"
            
            if [ "$check_integrity" = true ]; then
                if check_backup_integrity "$file"; then
                    validity="✅ 完好"
                else
                    validity="❌ 已损坏"
                fi
            fi
            
            # 安全地添加到数组，使用竖线作为分隔符
            backup_files+=("$file|$size|$date_epoch|$date_str|$relative_path|$validity|$db_name")
            total_size=$((total_size + size))
            count=$((count + 1))
        fi
    done < <(find "${filter_path}" -type f -name "*.tgz" 2>/dev/null || echo "")
    
    # 如果没有找到备份
    if [ ${#backup_files[@]} -eq 0 ]; then
        print_message $YELLOW "没有找到备份文件"
        return
    fi
    
    # 创建临时文件用于排序
    local tmp_file=$(mktemp)
    
    # 写入临时文件
    for item in "${backup_files[@]}"; do
        echo "$item" >> "$tmp_file"
    done
    
    # 清空数组
    backup_files=()
    
    # 按指定方式排序
    if [ "$SORT_BY" = "size" ]; then
        # 按大小排序
        if [ "$SORT_ORDER" = "asc" ]; then
            # 升序
            while IFS= read -r line; do
                backup_files+=("$line")
            done < <(sort -t'|' -k2,2n "$tmp_file")
        else
            # 降序
            while IFS= read -r line; do
                backup_files+=("$line")
            done < <(sort -t'|' -k2,2nr "$tmp_file")
        fi
    else
        # 按日期排序
        if [ "$SORT_ORDER" = "asc" ]; then
            # 升序
            while IFS= read -r line; do
                backup_files+=("$line")
            done < <(sort -t'|' -k3,3n "$tmp_file")
        else
            # 降序
            while IFS= read -r line; do
                backup_files+=("$line")
            done < <(sort -t'|' -k3,3nr "$tmp_file")
        fi
    fi
    
    # 删除临时文件
    rm -f "$tmp_file"
    
    # 限制显示数量
    if [ $SHOW_LATEST -gt 0 ] && [ $SHOW_LATEST -lt $count ]; then
        if [ "$SORT_ORDER" = "desc" ]; then
            backup_files=("${backup_files[@]:0:$SHOW_LATEST}")
        else
            backup_files=("${backup_files[@]:$((count - SHOW_LATEST))}")
        fi
        print_message $YELLOW "显示 $SHOW_LATEST 个备份（共 $count 个）"
    else
        print_message $YELLOW "显示全部 $count 个备份"
    fi
    
    # 显示表头
    echo -e "${BOLD}==================================================================================================${NC}"
    if [ "$SHOW_DETAILS" = true ]; then
        echo -e "${BOLD}备份日期          | 大小     | 数据库名称    | 路径                        | 时间     | 状态${NC}"
    else
        echo -e "${BOLD}备份日期          | 大小     | 数据库名称    | 路径${NC}"
    fi
    echo -e "${BOLD}==================================================================================================${NC}"
    
    # 显示备份列表
    for item in "${backup_files[@]}"; do
        IFS='|' read -r file size date_epoch date_str path validity db_name <<< "$item"
        local readable_size=$(convert_size "$size")
        local age=$(calculate_age "$date_str")
        
        if [ "$SHOW_DETAILS" = true ]; then
            printf "%-18s | %-8s | %-12s | %-28s | %-8s | %s\n" "$date_str" "$readable_size" "$db_name" "$path" "$age" "$validity"
        else
            printf "%-18s | %-8s | %-12s | %s\n" "$date_str" "$readable_size" "$db_name" "$path"
        fi
    done
    
    echo -e "${BOLD}==================================================================================================${NC}"
    
    # 显示统计信息
    local readable_total=$(convert_size $total_size)
    print_message $GREEN "统计信息:"
    print_message $GREEN "- 备份文件总数: $count"
    print_message $GREEN "- 备份总大小: $readable_total"
    
    # 显示额外的统计信息
    if [ $count -gt 1 ]; then
        local avg_size=$((total_size / count))
        local readable_avg=$(convert_size $avg_size)
        print_message $GREEN "- 平均大小: $readable_avg"
        
        # 计算备份频率
        if [ "$SORT_BY" = "date" ] && [ $count -gt 1 ]; then
            IFS='|' read -r _ _ first_epoch _ _ _ _ <<< "${backup_files[0]}"
            IFS='|' read -r _ _ last_epoch _ _ _ _ <<< "${backup_files[-1]}"
            
            # 确保排序顺序一致
            if [ "$SORT_ORDER" = "asc" ]; then
                local temp=$first_epoch
                first_epoch=$last_epoch
                last_epoch=$temp
            fi
            
            local time_span=$((first_epoch - last_epoch))
            local days=$((time_span / 86400))
            
            if [ $days -gt 0 ]; then
                local backups_per_day=$(echo "scale=2; $count / $days" | bc)
                print_message $GREEN "- 备份频率: 平均 ${backups_per_day} 个/天 (${days} 天内)"
            fi
        fi
        
        # 显示第一个和最后一个备份的日期
        IFS='|' read -r _ _ _ first_date _ _ _ <<< "${backup_files[0]}"
        IFS='|' read -r _ _ _ last_date _ _ _ <<< "${backup_files[-1]}"
        
        if [ "$SORT_ORDER" = "asc" ]; then
            print_message $GREEN "- 最早备份: $last_date"
            print_message $GREEN "- 最新备份: $first_date"
        else
            print_message $GREEN "- 最早备份: $first_date"
            print_message $GREEN "- 最新备份: $last_date"
        fi
    fi
}

# =================== 主程序 ===================
main() {
    # 解析命令行参数
    parse_args "$@"
    
    # 读取配置文件
    read_config
    
    # 检查备份目录是否存在
    if [ ! -d "${BACKUP_ROOT}" ]; then
        print_message $RED "错误: 备份目录不存在: ${BACKUP_ROOT}"
        exit 1
    fi
    
    # 显示备份列表和统计信息
    print_message $GREEN "MySQL备份文件列表："
    show_backups $CHECK_INTEGRITY
}

# 执行主程序
main "$@"
