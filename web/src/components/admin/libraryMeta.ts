/**
 * Media-library form vocabulary.
 *
 * These tables used to sit at the top of AdminView.vue next to twelve unrelated
 * tabs; they belong to the library editor, so they live here and are imported by
 * LibrariesTab / LibraryEditModal only.
 */

export const defaultMetadataOrder = ['local_nfo', 'tmdb', 'metatube']
export const defaultImageOrder = ['local_images', 'tmdb', 'metatube', 'embedded', 'screen_grabber']

export const metadataFetcherMeta: Record<string, { label: string; desc: string }> = {
  local_nfo: { label: '本地 NFO（Nfo）', desc: '扫描时优先读取影片同目录的 movie.nfo / tvshow.nfo / <文件名>.nfo' },
  tmdb: { label: 'TheMovieDb (TMDB)', desc: '允许通过 TMDB 刮削标题、简介、评分、分类与演职人员' },
  metatube: { label: 'MetaTube', desc: '允许通过 MetaTube 插件源刮削元数据（需先在插件管理中启用并配置 MetaTube）' },
}

export const imageFetcherMeta: Record<string, { label: string; desc: string }> = {
  local_images: { label: '本地伴生图片', desc: '扫描时优先使用同目录 poster.jpg / fanart.jpg / <文件名>-thumb.jpg 等图片' },
  tmdb: { label: 'TheMovieDb (TMDB)', desc: '允许在缺少本地图片时使用 TMDB 远程海报与背景图' },
  metatube: { label: 'MetaTube', desc: '允许在缺少本地图片时使用 MetaTube 远程海报与背景图' },
  embedded: { label: '内嵌图像提取器 (Embedded Image Extractor)', desc: '从 MKV 附件或 MP4 内嵌封面流提取封面（默认关闭，仅补缺）' },
  screen_grabber: { label: '视频画面截帧 (Screen Grabber)', desc: '使用 FFmpeg 在 10% 位置智能选帧并做 HDR 色调映射生成封面（默认关闭，仅补缺）' },
}

export const scheduleOptions = [
  { label: '关闭（仅靠实时监控 / 全局计划任务）', value: '' },
  { label: '每 15 分钟', value: '15m' },
  { label: '每 30 分钟', value: '30m' },
  { label: '每 1 小时', value: '1h' },
  { label: '每 6 小时', value: '6h' },
  { label: '每 12 小时', value: '12h' },
  { label: '每 24 小时', value: '24h' },
  { label: '每天凌晨 03:00', value: 'daily:03:00' },
  { label: '每天凌晨 04:00', value: 'daily:04:00' },
]

export const kindOptions = [
  { label: '电影 (movies)', value: 'movies' },
  { label: '剧集 (tvshows)', value: 'tvshows' },
  { label: '混合 (mixed)', value: 'mixed' },
  { label: '合集 (boxsets)', value: 'boxsets' },
]

export const libMovieScopeOptions = [
  { label: '仅同目录 (folder)', value: 'folder' },
  { label: '同媒体库内 (library)', value: 'library' },
  { label: '跨库虚拟聚合 (global)', value: 'global' },
]

export const libSeriesScopeOptions = [
  { label: '同媒体库内 (library)', value: 'library' },
  { label: '跨库虚拟聚合 (global)', value: 'global' },
]

export function defaultLibMetadataOptions() {
  return {
    metadata_fetchers: ['local_nfo', 'tmdb'],
    metadata_fetcher_order: [...defaultMetadataOrder],
    image_fetchers: ['local_images', 'tmdb'],
    image_fetcher_order: [...defaultImageOrder],
    auto_scrape_on_scan: false,
    ingest_extract_mediainfo: false,
    ingest_refresh_metadata: false,
    ingest_scan_intro: false,
    enable_douban_role: false,
    auto_add_to_collection: false,
    merge_movies_scope: 'library',
    merge_series_scope: 'library',
  }
}

export function normalizeLibMetadataOptions(raw: any) {
  const def = defaultLibMetadataOptions()
  if (!raw || typeof raw !== 'object') return def
  const mfOrder = Array.isArray(raw.metadata_fetcher_order) && raw.metadata_fetcher_order.length
    ? [...new Set([...raw.metadata_fetcher_order, ...defaultMetadataOrder])].filter((id) => defaultMetadataOrder.includes(id))
    : [...defaultMetadataOrder]
  const ifOrder = Array.isArray(raw.image_fetcher_order) && raw.image_fetcher_order.length
    ? [...new Set([...raw.image_fetcher_order, ...defaultImageOrder])].filter((id) => defaultImageOrder.includes(id))
    : [...defaultImageOrder]
  return {
    metadata_fetchers: Array.isArray(raw.metadata_fetchers)
      ? raw.metadata_fetchers.filter((id: string) => defaultMetadataOrder.includes(id))
      : [...def.metadata_fetchers],
    metadata_fetcher_order: mfOrder,
    image_fetchers: Array.isArray(raw.image_fetchers)
      ? raw.image_fetchers.filter((id: string) => defaultImageOrder.includes(id))
      : [...def.image_fetchers],
    image_fetcher_order: ifOrder,
    auto_scrape_on_scan: Boolean(raw.auto_scrape_on_scan),
    ingest_extract_mediainfo: Boolean(raw.ingest_extract_mediainfo),
    ingest_refresh_metadata: Boolean(raw.ingest_refresh_metadata),
    ingest_scan_intro: Boolean(raw.ingest_scan_intro),
    enable_douban_role: Boolean(raw.enable_douban_role),
    auto_add_to_collection: Boolean(raw.auto_add_to_collection),
    merge_movies_scope: raw.merge_movies_scope || 'library',
    merge_series_scope: raw.merge_series_scope || 'library',
  }
}

export function toggleFetcher(list: string[], id: string, checked: boolean) {
  const idx = list.indexOf(id)
  if (checked && idx === -1) {
    list.push(id)
  } else if (!checked && idx !== -1) {
    list.splice(idx, 1)
  }
}

export function moveFetcherOrder(order: string[], idx: number, delta: number) {
  const target = idx + delta
  if (target < 0 || target >= order.length) return
  const [item] = order.splice(idx, 1)
  order.splice(target, 0, item)
}

export function libHasImageFetcher(lib: any, id: string): boolean {
  const list = lib?.metadata_options?.image_fetchers
  if (!Array.isArray(list)) return id === 'local_images' || id === 'tmdb'
  return list.includes(id)
}

export function libHasDynamicCoverFetcher(lib: any): boolean {
  return libHasImageFetcher(lib, 'embedded') || libHasImageFetcher(lib, 'screen_grabber')
}

export function libHasTMDB(lib: any): boolean {
  const mf = lib?.metadata_options?.metadata_fetchers
  const imf = lib?.metadata_options?.image_fetchers
  if (!Array.isArray(mf) && !Array.isArray(imf)) return true
  return (Array.isArray(mf) && mf.includes('tmdb')) || (Array.isArray(imf) && imf.includes('tmdb'))
}

export function libHasMetaTube(lib: any): boolean {
  const mf = lib?.metadata_options?.metadata_fetchers
  const imf = lib?.metadata_options?.image_fetchers
  return (Array.isArray(mf) && mf.includes('metatube')) || (Array.isArray(imf) && imf.includes('metatube'))
}

export function libHasRemoteFetcher(lib: any): boolean {
  return libHasTMDB(lib) || libHasMetaTube(lib)
}

export function formatScheduleLabel(val?: string): string {
  if (!val) return ''
  const hit = scheduleOptions.find((o) => o.value === val)
  return hit ? hit.label : val
}
