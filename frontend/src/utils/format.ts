export function formatUnixTime(ts?: number): string {
  if (!ts || ts <= 0) return '—'
  const d = new Date(ts * 1000)
  const pad = (n: number) => String(n).padStart(2, '0')
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}:${pad(d.getSeconds())}`
}

export function formatShortTime(ts?: number): string {
  if (!ts || ts <= 0) return '—'
  const d = new Date(ts * 1000)
  const now = new Date()
  const pad = (n: number) => String(n).padStart(2, '0')
  const timePart = `${pad(d.getHours())}:${pad(d.getMinutes())}:${pad(d.getSeconds())}`
  if (
    d.getFullYear() === now.getFullYear() &&
    d.getMonth() === now.getMonth() &&
    d.getDate() === now.getDate()
  ) {
    return `今日 ${timePart}`
  }
  return `${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${timePart}`
}

export function formatRelativeTime(ts?: number): string {
  if (!ts || ts <= 0) return '从未执行'
  const diffSec = Math.floor(Date.now() / 1000) - ts
  if (diffSec < 10) return '刚刚'
  if (diffSec < 60) return `${diffSec} 秒前`
  if (diffSec < 3600) return `${Math.floor(diffSec / 60)} 分钟前`
  if (diffSec < 86400) return `${Math.floor(diffSec / 3600)} 小时前`
  return `${Math.floor(diffSec / 86400)} 天前`
}

export function formatRemainingTTL(expiresAt?: number): { text: string; urgent: boolean } {
  if (!expiresAt || expiresAt <= 0) return { text: '未签发', urgent: false }
  const remain = expiresAt - Math.floor(Date.now() / 1000)
  if (remain <= 0) return { text: '已到期 · 待自动续期', urgent: true }
  if (remain < 1800) return { text: `剩余 ${Math.max(1, Math.floor(remain / 60))} 分钟`, urgent: true }
  const hours = Math.floor(remain / 3600)
  const mins = Math.floor((remain % 3600) / 60)
  if (hours > 0) return { text: `剩余 ${hours}h ${mins}m`, urgent: false }
  return { text: `剩余 ${mins}m`, urgent: false }
}

export function formatDurationSec(startTs?: number, endTs?: number): string {
  if (!startTs || startTs <= 0) return '—'
  const finish = endTs && endTs > 0 ? endTs : Math.floor(Date.now() / 1000)
  const diff = Math.max(0, finish - startTs)
  if (diff < 60) return `${diff}s`
  const min = Math.floor(diff / 60)
  const sec = diff % 60
  return `${min}m ${sec}s`
}

export function formatUptime(sec?: number): string {
  if (!sec || sec < 0) return '—'
  if (sec < 60) return `${sec} 秒`
  if (sec < 3600) return `${Math.floor(sec / 60)} 分钟`
  const h = Math.floor(sec / 3600)
  const m = Math.floor((sec % 3600) / 60)
  if (h < 24) return `${h} 小时 ${m} 分`
  const d = Math.floor(h / 24)
  return `${d} 天 ${h % 24} 小时`
}

export interface ParsedCodecInfo {
  video?: string
  resolution?: string
  resolutionTag?: string
  audio?: string
}

// 解析后端返回的 "HEVC 3840x2160 / EAC3" 为结构化标签，方便表格清晰呈现。
export function parseCodecSummary(raw?: string): ParsedCodecInfo | null {
  if (!raw || !raw.trim()) return null
  const [leftPart, rightPart] = raw.split('/').map((s) => s.trim())
  const result: ParsedCodecInfo = {}
  if (leftPart) {
    const tokens = leftPart.split(/\s+/)
    result.video = tokens[0]
    if (tokens[1] && /^\d+x\d+$/i.test(tokens[1])) {
      result.resolution = tokens[1]
      const width = parseInt(tokens[1].split(/x/i)[0], 10)
      if (width >= 3800) result.resolutionTag = '4K'
      else if (width >= 1900) result.resolutionTag = '1080P'
      else if (width >= 1200) result.resolutionTag = '720P'
    }
  }
  if (rightPart) {
    result.audio = rightPart
  }
  return result
}
