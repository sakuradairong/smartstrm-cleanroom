import type { FNOSResult } from '../api/types'

export function fnosResultText(result: FNOSResult): string {
 if (result.status === 'failed') return `飞牛刷新告警：${result.error || '刷新失败'}（已生成文件保留）`
 if (result.status === 'success') return `飞牛已接受刷新：${result.libraries} 个媒体库 / ${result.directories} 个目录`
 return result.status === 'disabled' ? '飞牛刷新未启用' : '飞牛刷新已跳过（无扫描目录）'
}
