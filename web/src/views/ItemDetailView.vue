<template>
  <div class="space-y-8">
    <!-- Loading Skeleton -->
    <div v-if="loading && !item" class="glass-panel rounded-xl p-6 md:p-8 flex flex-col md:flex-row gap-6">
      <div class="w-44 sm:w-52 shrink-0 aspect-[2/3] rounded-lg skeleton-shimmer mx-auto md:mx-0"></div>
      <div class="flex-1 space-y-4">
        <div class="h-8 w-2/3 rounded-lg skeleton-shimmer"></div>
        <div class="h-4 w-1/3 rounded-lg skeleton-shimmer"></div>
        <div class="h-24 w-full rounded-lg skeleton-shimmer"></div>
        <div class="flex gap-2">
          <div class="h-10 w-32 rounded-lg skeleton-shimmer"></div>
          <div class="h-10 w-24 rounded-lg skeleton-shimmer"></div>
        </div>
      </div>
    </div>

    <!-- Error State -->
    <StateBlock
      v-else-if="loadError"
      kind="error"
      title="条目加载失败"
      :description="loadError"
      class="mx-auto max-w-xl"
    >
      <n-button size="small" type="primary" @click="load">重试</n-button>
      <n-button size="small" secondary @click="router.back()">返回上一页</n-button>
    </StateBlock>

    <template v-else-if="item">
      <!-- Hero -->
      <div class="relative rounded-xl overflow-hidden glass-panel">
        <div
          v-if="backdropUrl"
          class="absolute inset-0 bg-cover bg-center scale-105 opacity-25 pointer-events-none"
          :style="{ backgroundImage: `url(${backdropUrl})` }"
          aria-hidden="true"
        ></div>
        <div class="absolute inset-0 pointer-events-none" style="background: var(--surface)"></div>

        <div class="relative z-10 p-5 sm:p-7 lg:p-9 flex flex-col md:flex-row gap-6 lg:gap-8">
          <!-- Poster Frame -->
          <div class="w-40 sm:w-48 lg:w-56 shrink-0 mx-auto md:mx-0">
            <div class="rounded-xl overflow-hidden glass-card p-1.5 aspect-[2/3]">
              <img
                v-if="posterUrl"
                :src="posterUrl"
                :alt="item.Name"
                class="w-full h-full object-cover rounded-lg"
              />
              <div
                v-else
                class="w-full h-full rounded-lg flex items-center justify-center text-xs text-ink-muted p-4 text-center bg-[var(--surface-sunken)]"
              >
                {{ item.Name }}
              </div>
            </div>
          </div>

          <!-- Metadata Column -->
          <div class="flex-1 min-w-0 space-y-4">
            <div class="space-y-1">
              <div class="flex flex-wrap items-baseline gap-2.5">
                <h1 class="text-2xl sm:text-3xl lg:text-4xl font-bold text-ink tracking-tight leading-tight">
                  {{ item.Name }}
                </h1>
                <span v-if="item.ProductionYear" class="text-lg font-medium text-ink-muted">
                  ({{ item.ProductionYear }})
                </span>
              </div>
              <div v-if="item.OriginalTitle && item.OriginalTitle !== item.Name" class="text-sm text-ink-muted">
                {{ item.OriginalTitle }}
              </div>
              <div v-if="item.Taglines?.length" class="text-xs italic text-[var(--accent)] pt-0.5">
                “{{ item.Taglines[0] }}”
              </div>
            </div>

            <!-- Ratings, Genres & Media Spec Badges -->
            <div class="flex flex-wrap items-center gap-2 text-xs">
              <span
                v-if="item.CommunityRating"
                class="px-2.5 py-1 rounded-lg border border-[var(--border)] text-[var(--text-secondary)] font-bold"
                style="background: rgba(245, 158, 11, 0.14)"
              >
                ★ {{ Number(item.CommunityRating).toFixed(1) }}
              </span>
              <span
                v-if="item.OfficialRating"
                class="px-2.5 py-1 rounded-lg glass-pill text-ink-secondary font-semibold"
              >
                {{ item.OfficialRating }}
              </span>
              <span
                v-if="runtimeLabel"
                class="px-2.5 py-1 rounded-lg glass-pill text-ink-secondary font-medium"
              >
                ⏱ {{ runtimeLabel }}
              </span>
              <span
                v-for="spec in mediaSpecs"
                :key="spec"
                class="px-2.5 py-1 rounded-lg bg-[var(--accent-soft)] border border-[var(--accent)] text-[var(--accent)] font-semibold"
              >
                {{ spec }}
              </span>
              <span
                v-if="introBadgeText"
                class="px-2.5 py-1 rounded-lg border border-[var(--border)] text-[var(--text-primary)] font-semibold"
                style="background: rgba(16, 185, 129, 0.12)"
              >
                ⏭ {{ introBadgeText }}
              </span>
              <span
                v-if="creditsBadgeText"
                class="px-2.5 py-1 rounded-lg border border-[var(--border)] text-[var(--text-secondary)] font-semibold"
                style="background: rgba(99, 102, 241, 0.12)"
              >
                🏁 {{ creditsBadgeText }}
              </span>
              <span
                v-for="g in item.Genres || []"
                :key="g"
                class="px-2.5 py-1 rounded-lg neu-inset text-ink-secondary font-medium"
              >
                {{ g }}
              </span>
            </div>

            <p v-if="item.Overview" class="text-sm text-ink-secondary leading-relaxed max-w-4xl">
              {{ item.Overview }}
            </p>

            <!-- Multi-Version Selector -->
            <div v-if="mediaSources.length > 1" class="flex flex-wrap items-center gap-2 pt-1">
              <span id="version-selector-label" class="text-xs font-semibold text-ink-muted">
                版本 ({{ mediaSources.length }}):
              </span>
              <button
                v-for="(src, idx) in mediaSources"
                :key="src.Id"
                type="button"
                class="px-3 py-1 rounded-lg text-xs font-semibold transition"
                :class="
                  activeSourceId === src.Id
                    ? 'accent-gradient'
                    : 'glass-pill text-ink-secondary hover:text-[var(--accent)]'
                "
                :style="activeSourceId === src.Id ? 'color: #fff' : undefined"
                :aria-pressed="activeSourceId === src.Id"
                :aria-label="`选择版本 ${sourceLabel(src, idx)}`"
                @click="selectSource(src.Id)"
              >
                {{ sourceLabel(src, idx) }}
              </button>
              <n-button v-if="auth.isAdmin" size="tiny" quaternary type="warning" @click="splitVersions">
                拆分版本
              </n-button>
            </div>

            <!-- Action Buttons -->
            <div class="flex flex-wrap items-center gap-2.5 pt-2">
              <button
                v-if="item.Type === 'Movie' || item.Type === 'Episode'"
                type="button"
                class="px-5 py-2.5 rounded-xl accent-gradient text-sm font-semibold hover:brightness-110 active:scale-[0.98] transition flex items-center gap-2"
                style="color: #fff"
                @click="router.push({ name: 'play', params: { id: item.Id }, query: activeSourceId ? { source: activeSourceId } : undefined })"
              >
                <IconPlay class="w-4 h-4" fill="currentColor" aria-hidden="true" />
                <span>{{ item.UserData?.PlaybackPositionTicks > 0 ? '继续播放' : '播放' }}</span>
              </button>

              <template v-if="externalPlay">
                <n-button secondary @click="copyDirectUrl">复制直链</n-button>
                <n-button quaternary tag="a" :href="externalPlay.players.iina">IINA</n-button>
                <n-button quaternary tag="a" :href="externalPlay.players.potplayer">PotPlayer</n-button>
                <n-button quaternary tag="a" :href="externalPlay.players.infuse">Infuse</n-button>
                <n-button v-if="externalPlay.players.vlc" quaternary tag="a" :href="externalPlay.players.vlc">VLC</n-button>
              </template>

              <n-button :type="item.UserData?.IsFavorite ? 'error' : 'default'" secondary @click="toggleFavorite">
                <IconHeart class="w-4 h-4" :fill="item.UserData?.IsFavorite ? 'currentColor' : 'none'" aria-hidden="true" />
                {{ item.UserData?.IsFavorite ? '已收藏' : '收藏' }}
              </n-button>
              <n-button :type="item.UserData?.Played ? 'success' : 'default'" secondary @click="togglePlayed">
                {{ item.UserData?.Played ? '✓ 已观看' : '标记已看' }}
              </n-button>
              <n-button v-if="auth.isAdmin" secondary type="info" @click="showMetaEditor = true">
                ✎ 编辑元数据
              </n-button>
              <n-dropdown
                v-if="auth.isAdmin"
                trigger="click"
                :options="adminMenuOptions"
                @select="onAdminMenuSelect"
              >
                <n-button secondary :loading="adminActionBusy">
                <template #icon><IconSettings class="w-4 h-4" aria-hidden="true" /></template>
                <span class="inline-flex items-center gap-1">
                  更多管理
                  <IconChevronDown class="w-3.5 h-3.5" aria-hidden="true" />
                </span>
              </n-button>
              </n-dropdown>
            </div>
          </div>
        </div>
      </div>

      <!-- TV Seasons & Episodes -->
      <section v-if="item.Type === 'Series' && seasons.length > 0" class="space-y-4">
        <SectionHeader title="分季剧集">
          <button
            v-for="s in seasons"
            :key="s.Id"
            type="button"
            class="px-3.5 py-1.5 rounded-lg text-xs font-semibold transition"
            :class="
              activeSeasonId === s.Id
                ? 'accent-gradient'
                : 'glass-pill text-ink-secondary hover:text-[var(--accent)]'
            "
            :style="activeSeasonId === s.Id ? 'color: #fff' : undefined"
            :aria-pressed="activeSeasonId === s.Id"
            :aria-label="`查看 ${s.Name} 剧集`"
            @click="selectSeason(s.Id)"
          >
            {{ s.Name }}
          </button>
        </SectionHeader>

        <div class="grid grid-cols-1 lg:grid-cols-2 3xl:grid-cols-3 gap-4">
          <div
            v-for="ep in episodes"
            :key="ep.Id"
            class="glass-card glass-card-interactive rounded-xl p-3 flex gap-3.5 items-center"
          >
            <!-- Episode 16:9 Thumbnail -->
            <div
              class="relative w-32 sm:w-40 aspect-video rounded-lg overflow-hidden bg-[var(--surface-sunken)] shrink-0 cursor-pointer group"
              role="button"
              tabindex="0"
              :aria-label="`播放 E${ep.IndexNumber ?? '?'} ${ep.Name}`"
              @click="router.push({ name: 'play', params: { id: ep.Id } })"
              @keydown.enter.prevent="router.push({ name: 'play', params: { id: ep.Id } })"
              @keydown.space.prevent="router.push({ name: 'play', params: { id: ep.Id } })"
            >
              <img
                v-if="episodeThumbUrl(ep)"
                :src="episodeThumbUrl(ep)"
                :alt="ep.Name"
                loading="lazy"
                class="w-full h-full object-cover group-hover:scale-105 transition duration-300"
              />
              <div v-else class="w-full h-full flex items-center justify-center text-xs font-semibold text-ink-muted">
                E{{ ep.IndexNumber ?? '?' }}
              </div>
              <div
                class="absolute inset-0 opacity-0 group-hover:opacity-100 transition flex items-center justify-center"
                style="background: rgba(0, 0, 0, 0.25)"
              >
                <div class="w-9 h-9 rounded-full bg-[var(--surface)] text-[var(--accent)] flex items-center justify-center" aria-hidden="true">▶</div>
              </div>
              <div
                v-if="ep.UserData?.Played"
                class="absolute top-1.5 left-1.5 px-1.5 py-0.5 rounded-md text-xs font-semibold"
                style="background: #059669; color: #fff"
              >
                已看
              </div>
              <div
                v-if="ep.UserData?.PlayedPercentage > 0 && !ep.UserData?.Played"
                class="absolute bottom-0 inset-x-0 h-1"
                style="background: rgba(0, 0, 0, 0.4)"
              >
                <div
                  class="h-full"
                  :style="{ width: `${Math.min(100, Math.round(ep.UserData.PlayedPercentage))}%`, background: 'linear-gradient(90deg, #0ea5e9, #6366f1)' }"
                ></div>
              </div>
            </div>

            <div class="min-w-0 flex-1 space-y-1">
              <div class="flex items-center justify-between gap-2">
                <div class="text-sm font-semibold text-ink truncate">
                  E{{ ep.IndexNumber ?? '?' }} · {{ ep.Name }}
                </div>
                <span v-if="ep.RunTimeTicks" class="text-xs text-ink-muted shrink-0">
                  {{ formatRuntime(ep.RunTimeTicks) }}
                </span>
              </div>
              <div v-if="ep.Overview" class="text-xs text-ink-muted line-clamp-2 leading-relaxed">
                {{ ep.Overview }}
              </div>
              <div class="flex items-center gap-2 pt-1">
                <n-button size="tiny" type="primary" @click="router.push({ name: 'play', params: { id: ep.Id } })">
                  <IconPlay class="w-4 h-4" fill="currentColor" aria-hidden="true" />
                播放
                </n-button>
                <n-button size="tiny" secondary @click="router.push({ name: 'item', params: { id: ep.Id } })">
                  详情
                </n-button>
              </div>
            </div>
          </div>
        </div>
      </section>

      <!-- Missing Episodes (Phase 3) -->
      <section v-if="item.Type === 'Series' && missingEpisodes.length > 0" class="space-y-3">
        <SectionHeader title="缺失剧集">
          <template #meta>
            <span class="text-sm font-normal text-ink-muted">({{ missingEpisodes.length }} 集未入库)</span>
          </template>
          <n-button size="tiny" secondary @click="showMissingEpisodes = !showMissingEpisodes">
            {{ showMissingEpisodes ? '收起' : '展开查看' }}
          </n-button>
        </SectionHeader>
        <div v-if="showMissingEpisodes" class="grid grid-cols-1 sm:grid-cols-2 lg:grid-cols-3 gap-3">
          <div
            v-for="(mep, idx) in missingEpisodes"
            :key="`${mep.seasonNumber}-${mep.episodeNumber}-${idx}`"
            class="glass-card rounded-xl p-3 space-y-1 opacity-85"
          >
            <div class="flex items-center justify-between gap-2 text-xs">
              <span class="font-semibold text-ink truncate">
                S{{ String(mep.seasonNumber).padStart(2, '0') }}E{{ String(mep.episodeNumber).padStart(2, '0') }} · {{ mep.name || '未命名' }}
              </span>
              <span v-if="mep.premiereDate" class="text-xs text-ink-muted shrink-0">
                {{ mep.premiereDate.slice(0, 10) }}
              </span>
            </div>
            <div v-if="mep.overview" class="text-xs text-ink-muted line-clamp-2">{{ mep.overview }}</div>
          </div>
        </div>
      </section>

      <!-- Media Info -->
      <section v-if="(item.Type === 'Movie' || item.Type === 'Episode') && activeSource" class="space-y-3">
        <SectionHeader title="媒体信息" />
        <div class="glass-panel rounded-xl p-4 sm:p-5 space-y-3 text-xs sm:text-sm">
          <div v-if="activeSource.Path" class="flex flex-col sm:flex-row sm:items-start gap-2">
            <span class="text-ink-muted font-semibold shrink-0 sm:w-20 pt-0.5">
              {{ activeSource.IsRemote || activeSource.Protocol === 'Http' ? 'STRM 地址' : '文件路径' }}
            </span>
            <div class="flex-1 min-w-0 flex items-start gap-2">
              <code class="flex-1 min-w-0 break-all px-2.5 py-1.5 rounded-lg neu-inset text-xs text-ink font-mono select-all">
                {{ activeSource.Path }}
              </code>
              <n-button size="tiny" secondary @click="copyMediaPath">复制</n-button>
            </div>
          </div>
          <div v-if="mediaInfoSummary.length > 0" class="flex flex-col sm:flex-row sm:items-center gap-2">
            <span class="text-ink-muted font-semibold shrink-0 sm:w-20">规格参数</span>
            <div class="flex flex-wrap items-center gap-2">
              <span v-for="entry in mediaInfoSummary" :key="entry" class="px-2.5 py-1 rounded-lg glass-pill text-xs text-ink-secondary">
                {{ entry }}
              </span>
            </div>
          </div>
          <div v-if="mediaStreamsList.length > 0" class="flex flex-col sm:flex-row sm:items-start gap-2">
            <span class="text-ink-muted font-semibold shrink-0 sm:w-20 pt-0.5">媒体流</span>
            <div class="flex-1 min-w-0 flex flex-wrap gap-2">
              <span
                v-for="st in mediaStreamsList"
                :key="`${st.Type}-${st.Index}`"
                class="px-2.5 py-1 rounded-lg neu-inset text-xs text-ink-secondary"
              >
                <strong class="text-ink">{{ streamTypeLabel(st.Type) }}</strong>
                <span class="ml-1.5">{{ st.DisplayTitle || st.Codec || '未知' }}</span>
              </span>
            </div>
          </div>
        </div>
      </section>

      <!-- Cast & Crew -->
      <section v-if="item.People && item.People.length > 0" class="space-y-3">
        <SectionHeader title="演职人员">
          <n-button
            v-if="item.People.length > 20"
            size="tiny"
            secondary
            @click="showAllPeople = !showAllPeople"
          >
            {{ showAllPeople ? '收起' : `显示全部 ${item.People.length} 人` }}
          </n-button>
        </SectionHeader>
        <div class="glass-rail">
          <div
            v-for="person in displayedPeople"
            :key="person.Id + person.Type"
            class="glass-card rounded-xl p-3 w-28 sm:w-32 shrink-0 text-center snap-start cursor-pointer hover:border-[var(--accent)]/40 transition-colors"
            role="button"
            tabindex="0"
            @click="openPerson(person)"
            @keydown.enter="openPerson(person)"
          >
            <div class="w-16 h-16 mx-auto rounded-full overflow-hidden neu-inset mb-2">
              <img
                v-if="person.PrimaryImageTag"
                :src="personImageUrl(person.Id)"
                :alt="person.Name"
                loading="lazy"
                class="w-full h-full object-cover"
              />
              <div v-else class="w-full h-full flex items-center justify-center text-sm font-semibold text-ink-muted">
                {{ person.Name.slice(0, 1) }}
              </div>
            </div>
            <div class="text-xs font-semibold text-ink truncate">{{ person.Name }}</div>
            <div class="text-xs text-ink-muted truncate mt-0.5">{{ personRoleLabel(person) }}</div>
          </div>
        </div>
      </section>

      <!-- BoxSet Collections -->
      <section v-if="item.Type === 'BoxSet'" class="space-y-3.5">
        <SectionHeader title="合集内容" />
        <div v-if="boxsetItems.length > 0" class="poster-grid">
          <PosterCard v-for="member in boxsetItems" :key="member.Id" :item="member" />
        </div>
        <StateBlock v-else compact kind="empty" title="这个合集里还没有影片。" />
      </section>

      <!-- Similar Recommendations -->
      <section v-if="similarItems.length > 0" class="space-y-3.5">
        <SectionHeader title="相关推荐" />
        <div class="poster-grid">
          <PosterCard v-for="sim in similarItems" :key="sim.Id" :item="sim" />
        </div>
      </section>

      <!-- Admin Metadata Editor Modal -->
      <MetadataEditorModal
        v-if="auth.isAdmin && item"
        v-model:show="showMetaEditor"
        :item-id="item.Id"
        @saved="onMetadataSaved"
      />

      <!-- Person Detail Modal -->
      <n-modal
        v-model:show="showPersonModal"
        preset="card"
        :title="personDetail?.Name || selectedPerson?.Name || '演员资料'"
        class="max-w-lg w-full"
      >
        <div v-if="personLoading" class="py-8 text-center text-xs text-ink-muted">加载中...</div>
        <div v-else class="space-y-4 max-h-[80vh] overflow-y-auto pr-1">
          <div class="flex gap-4 items-start">
            <div class="w-24 h-24 rounded-xl overflow-hidden neu-inset shrink-0">
              <img
                v-if="personDisplayImageTag()"
                :src="personImageUrl(personDetail?.Id || selectedPerson?.Id)"
                :alt="personDetail?.Name || selectedPerson?.Name"
                class="w-full h-full object-cover"
              />
              <div v-else class="w-full h-full flex items-center justify-center text-xl font-semibold text-ink-muted">
                {{ (personDetail?.Name || selectedPerson?.Name || '?').slice(0, 1) }}
              </div>
            </div>
            <div class="min-w-0 flex-1 space-y-1.5 text-xs">
              <div class="text-base font-semibold text-ink">{{ personDetail?.Name || selectedPerson?.Name }}</div>
              <div v-if="personPremiereDate()" class="text-ink-muted">生日：{{ personPremiereDate() }}</div>
              <div v-if="personDetail?.ProductionLocations?.length" class="flex flex-wrap items-center gap-1.5">
                <span class="text-ink-muted">出生地：</span>
                <span
                  v-for="loc in personDetail.ProductionLocations"
                  :key="loc"
                  class="px-2 py-0.5 rounded-full bg-[var(--surface-sunken)] text-ink-secondary"
                >
                  {{ loc }}
                </span>
              </div>
              <div v-if="personMetaTubeId()" class="text-ink-muted break-all">
                MetaTube：{{ personMetaTubeId() }}
              </div>
            </div>
          </div>
          <div>
            <div class="text-xs font-semibold text-ink-secondary mb-1.5">简介</div>
            <div class="text-xs leading-relaxed text-ink-secondary whitespace-pre-wrap">
              {{ personDetail?.Overview || '暂无简介' }}
            </div>
          </div>
          <div v-if="auth.isAdmin" class="flex justify-end pt-1">
            <n-button
              size="small"
              type="primary"
              secondary
              :loading="personRefreshing"
              @click="refreshPersonMetaTube"
            >
              刷新 MetaTube 演员资料
            </n-button>
          </div>
        </div>
      </n-modal>

      <!-- Admin MediaInfo Diagnostic Modal -->
      <n-modal v-model:show="showDiagnoseModal" preset="card" title="MediaInfo 诊断信息" class="max-w-2xl w-full">
        <div class="max-h-[85vh] overflow-y-auto">
          <div v-if="!diagnoseData" class="py-6 text-center text-xs text-ink-muted">加载中...</div>
          <pre v-else class="rounded-lg neu-inset p-3 text-xs font-mono overflow-auto max-h-[70vh] text-ink-secondary whitespace-pre-wrap break-all">{{ JSON.stringify(diagnoseData, null, 2) }}</pre>
        </div>
      </n-modal>

      <!-- Admin Manual Intro/Credits Modal -->
      <n-modal v-model:show="showIntroEditorModal" preset="card" title="设置片头 / 片尾跳过时间" class="max-w-md w-full">
        <div class="space-y-3 text-xs max-h-[85vh] overflow-y-auto">
          <div class="grid grid-cols-3 gap-2">
            <div>
              <div class="text-ink-muted mb-1">片头开始(秒)</div>
              <n-input-number v-model:value="introEditor.intro_start_secs" size="small" :min="0" class="w-full" aria-label="片头开始时间（秒）" />
            </div>
            <div>
              <div class="text-ink-muted mb-1">片头结束(秒)</div>
              <n-input-number v-model:value="introEditor.intro_end_secs" size="small" :min="0" class="w-full" aria-label="片头结束时间（秒）" />
            </div>
            <div>
              <div class="text-ink-muted mb-1">片尾开始(秒)</div>
              <n-input-number v-model:value="introEditor.credits_start_secs" size="small" :min="0" class="w-full" aria-label="片尾开始时间（秒）" />
            </div>
          </div>
          <n-checkbox v-if="item?.Type === 'Episode'" v-model:checked="introEditor.apply_season">
            同时应用到所属整季全部单集
          </n-checkbox>
        </div>
        <template #footer>
          <div class="flex items-center justify-between gap-2">
            <n-button size="small" type="error" quaternary :loading="adminActionBusy" @click="confirmClearIntro">清除标记</n-button>
            <div class="flex gap-2">
              <n-button size="small" secondary @click="showIntroEditorModal = false">取消</n-button>
              <n-button size="small" type="primary" :loading="adminActionBusy" @click="confirmSaveIntro">保存标记</n-button>
            </div>
          </div>
        </template>
      </n-modal>

      <!-- Admin Delete / DeepDelete Confirmation Modal -->
      <n-modal v-model:show="showDeleteModal" preset="card" title="确认删除条目" class="max-w-md w-full">
        <div class="space-y-3 text-xs text-ink-secondary max-h-[85vh] overflow-y-auto">
          <p>确定要删除 <strong class="text-ink">{{ item?.Name }}</strong> 吗？</p>
          <n-checkbox v-model:checked="deleteDeepPhysical" :disabled="!mediainfoPluginEnabled">
            同时深度删除磁盘物理文件、伴生文件与空父目录（需先在插件管理启用 MediaInfoKeeper，并配置「深度删除」白名单目录）
          </n-checkbox>
        </div>
        <template #footer>
          <div class="flex justify-end gap-2">
            <n-button size="small" secondary @click="showDeleteModal = false">取消</n-button>
            <n-button size="small" type="error" :loading="adminActionBusy" @click="confirmDeleteItem">
              {{ deleteDeepPhysical ? '确认深度删除' : '确认移除条目' }}
            </n-button>
          </div>
        </template>
      </n-modal>
    </template>
  </div>
</template>

<script setup lang="ts">
import { computed, onMounted, reactive, ref, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { NButton, NCheckbox, NDropdown, NInputNumber, NModal, useMessage } from 'naive-ui'
import IconChevronDown from '~icons/lucide/chevron-down'
import IconHeart from '~icons/lucide/heart'
import IconPlay from '~icons/lucide/play'
import IconSettings from '~icons/lucide/settings'
import {
  apiFetch,
  clearItemIntro,
  deleteAdminItem,
  deleteItemMediaInfoJSON,
  diagnoseItemMediaInfo,
  extractItemMediaInfo,
  getEnabledPlugins,
  getItemMissingEpisodes,
  getToken,
  invalidateApiCache,
  isPluginDisabledError,
  itemImageUrl,
  scanIntroSkip,
  scrapeSeriesEpisodes,
  setItemIntroManual,
} from '../api/client'
import { useConfirm } from '../composables/useConfirm'
import { useAuthStore } from '../stores/auth'
import MetadataEditorModal from '../components/MetadataEditorModal.vue'
import PosterCard from '../components/PosterCard.vue'
import SectionHeader from '../components/SectionHeader.vue'
import StateBlock from '../components/StateBlock.vue'

const route = useRoute()
const router = useRouter()
const auth = useAuthStore()
const message = useMessage()
const { confirmCatastrophic } = useConfirm()

const mediainfoPluginEnabled = ref(false)

let pluginEnabledSeq = 0
async function refreshPluginEnabled() {
  const seq = ++pluginEnabledSeq
  try {
    const res = await getEnabledPlugins()
    if (seq !== pluginEnabledSeq) return
    const ids = Array.isArray(res?.enabled) ? res.enabled : []
    mediainfoPluginEnabled.value = ids.includes('mediainfo-keeper')
  } catch {
    if (seq !== pluginEnabledSeq) return
    mediainfoPluginEnabled.value = false
  }
}
const loading = ref(true)
const loadError = ref('')
const item = ref<any>(null)
const seasons = ref<any[]>([])
const episodes = ref<any[]>([])
const boxsetItems = ref<any[]>([])
const similarItems = ref<any[]>([])
const activeSeasonId = ref('')
const activeSourceId = ref('')
const externalPlay = ref<any>(null)
const showMetaEditor = ref(false)
const showAllPeople = ref(false)
const showPersonModal = ref(false)
const selectedPerson = ref<any>(null)
const personDetail = ref<any>(null)
const personLoading = ref(false)
const personRefreshing = ref(false)
interface MissingEpisodeItem {
  seasonNumber: number
  episodeNumber: number
  name: string
  premiereDate: string
  overview: string
}

function normalizeMissingEpisode(raw: any): MissingEpisodeItem {
  const seasonNum = Number(raw?.season_number ?? raw?.ParentIndexNumber ?? 0)
  const episodeNum = Number(raw?.episode_number ?? raw?.IndexNumber ?? 0)
  return {
    seasonNumber: Number.isFinite(seasonNum) ? Math.trunc(seasonNum) : 0,
    episodeNumber: Number.isFinite(episodeNum) ? Math.trunc(episodeNum) : 0,
    name: String(raw?.name ?? raw?.Name ?? '').trim(),
    premiereDate: String(raw?.premiere_date ?? raw?.PremiereDate ?? '').trim(),
    overview: String(raw?.overview ?? raw?.Overview ?? '').trim(),
  }
}

const introData = ref<any>(null)
const missingEpisodes = ref<MissingEpisodeItem[]>([])
const showMissingEpisodes = ref(false)

const adminActionBusy = ref(false)
const showDiagnoseModal = ref(false)
const diagnoseData = ref<any>(null)
const showIntroEditorModal = ref(false)
const introEditor = reactive({
  intro_start_secs: 0,
  intro_end_secs: 90,
  credits_start_secs: 0,
  apply_season: false,
})
const showDeleteModal = ref(false)
const deleteDeepPhysical = ref(false)

function formatSecHMS(secs: number): string {
  const s = Math.max(0, Math.round(secs))
  const m = Math.floor(s / 60)
  const r = s % 60
  return `${String(m).padStart(2, '0')}:${String(r).padStart(2, '0')}`
}

const introBadgeText = computed(() => {
  const d = introData.value
  if (!d) return ''
  const start = Number(d.intro_start_secs || (d.intro_start_ticks ? d.intro_start_ticks / 1e7 : 0))
  const end = Number(d.intro_end_secs || (d.intro_end_ticks ? d.intro_end_ticks / 1e7 : 0))
  if (end <= 0) return ''
  return `片头 ${formatSecHMS(start)} - ${formatSecHMS(end)}`
})

const creditsBadgeText = computed(() => {
  const d = introData.value
  if (!d) return ''
  const c = Number(d.credits_start_secs || (d.credits_start_ticks ? d.credits_start_ticks / 1e7 : 0))
  if (c <= 0) return ''
  return `片尾 ${formatSecHMS(c)}`
})

const adminMenuOptions = computed(() => {
  const opts: any[] = []
  const t = item.value?.Type
  if (t === 'Movie' || t === 'Episode') {
    opts.push(
      {
        label: mediainfoPluginEnabled.value
          ? '⚡ 提取并持久化 MediaInfo'
          : '⚡ 提取并持久化 MediaInfo（需启用 MediaInfoKeeper 插件）',
        key: 'extract_mi',
        disabled: !mediainfoPluginEnabled.value,
      },
      { label: '🩺 MediaInfo 诊断', key: 'diagnose_mi' },
      {
        label: mediainfoPluginEnabled.value
          ? '🗑 删除持久化 JSON'
          : '🗑 删除持久化 JSON（需启用 MediaInfoKeeper 插件）',
        key: 'delete_mi_json',
        disabled: !mediainfoPluginEnabled.value,
      },
      { type: 'divider', key: 'd1' },
      { label: '⏱ 手动设置 / 清除片头片尾', key: 'edit_intro' },
    )
  }
  if (t === 'Series' || t === 'Season' || t === 'Episode') {
    opts.push({
      label: mediainfoPluginEnabled.value ? '🔎 扫描片头片尾' : '🔎 扫描片头片尾（需启用 MediaInfoKeeper 插件）',
      key: 'scan_intro',
      disabled: !mediainfoPluginEnabled.value,
    })
  }
  if (t === 'Series') {
    opts.push({ label: '刷新剧集组与季集元数据', key: 'scrape_episodes' })
  }
  opts.push(
    { type: 'divider', key: 'd2' },
    { label: '❌ 删除 / 深度删除条目', key: 'delete_item' },
  )
  return opts
})

async function onAdminMenuSelect(key: string) {
  if (!item.value) return
  const id = item.value.Id
  if (key === 'diagnose_mi') {
    diagnoseData.value = null
    showDiagnoseModal.value = true
    try {
      diagnoseData.value = await diagnoseItemMediaInfo(id)
    } catch (e: any) {
      diagnoseData.value = { error: e.message || '诊断失败' }
    }
    return
  }
  if (key === 'edit_intro') {
    const d = introData.value || {}
    introEditor.intro_start_secs = Math.round(Number(d.intro_start_secs || (d.intro_start_ticks ? d.intro_start_ticks / 1e7 : 0)))
    introEditor.intro_end_secs = Math.round(Number(d.intro_end_secs || (d.intro_end_ticks ? d.intro_end_ticks / 1e7 : 90)))
    introEditor.credits_start_secs = Math.round(Number(d.credits_start_secs || (d.credits_start_ticks ? d.credits_start_ticks / 1e7 : 0)))
    introEditor.apply_season = false
    showIntroEditorModal.value = true
    return
  }
  if (key === 'delete_item') {
    deleteDeepPhysical.value = false
    showDeleteModal.value = true
    return
  }
  if ((key === 'extract_mi' || key === 'delete_mi_json' || key === 'scan_intro') && !mediainfoPluginEnabled.value) {
    message.warning('请先启用 MediaInfoKeeper 插件')
    return
  }
  adminActionBusy.value = true
  try {
    if (key === 'extract_mi') {
      await extractItemMediaInfo(id, true)
      message.success('MediaInfo 提取完成')
      await load()
    } else if (key === 'delete_mi_json') {
      await deleteItemMediaInfoJSON(id)
      message.success('已删除关联的持久化 MediaInfo JSON')
    } else if (key === 'scan_intro') {
      const body = item.value.Type === 'Series'
        ? { series_id: id }
        : item.value.SeriesId
          ? { series_id: item.value.SeriesId, season_num: item.value.ParentIndexNumber || 1 }
          : { item_id: id }
      await scanIntroSkip(body)
      message.success('片头片尾扫描任务已加入后台队列')
    } else if (key === 'scrape_episodes') {
      await scrapeSeriesEpisodes(id)
      invalidateApiCache('/emby/')
      message.success('剧集组与季集元数据刷新完成')
      await load()
    }
  } catch (e: any) {
    if (isPluginDisabledError(e)) {
      mediainfoPluginEnabled.value = false
      message.warning('请先启用 MediaInfoKeeper 插件')
    } else {
      message.error(e.message || '操作失败')
    }
  } finally {
    adminActionBusy.value = false
  }
}

async function confirmSaveIntro() {
  if (!item.value) return
  adminActionBusy.value = true
  try {
    await setItemIntroManual(item.value.Id, {
      intro_start_secs: introEditor.intro_start_secs,
      intro_end_secs: introEditor.intro_end_secs,
      credits_start_secs: introEditor.credits_start_secs,
      apply_season: introEditor.apply_season,
    })
    showIntroEditorModal.value = false
    message.success('片头片尾标记已保存')
    introData.value = await apiFetch(`/api/web/intro/${item.value.Id}`).catch(() => null)
  } catch (e: any) {
    message.error(e.message || '保存失败')
  } finally {
    adminActionBusy.value = false
  }
}

async function confirmClearIntro() {
  if (!item.value) return
  adminActionBusy.value = true
  try {
    await clearItemIntro(item.value.Id, introEditor.apply_season)
    showIntroEditorModal.value = false
    introData.value = null
    message.success('片头片尾标记已清除')
  } catch (e: any) {
    message.error(e.message || '清除失败')
  } finally {
    adminActionBusy.value = false
  }
}

async function confirmDeleteItem() {
  if (!item.value) return
  if (deleteDeepPhysical.value && !mediainfoPluginEnabled.value) {
    deleteDeepPhysical.value = false
    message.warning('请先启用 MediaInfoKeeper 插件')
    return
  }
  if (deleteDeepPhysical.value) {
    const ok = await confirmCatastrophic({
      title: '深度删除磁盘文件',
      content: `将从磁盘上永久删除「${item.value.Name}」的全部媒体文件、字幕与同目录附属文件，并移除条目。文件不会进入回收站，无法恢复。`,
      positiveText: '确认深度删除',
    })
    if (!ok) return
  }
  adminActionBusy.value = true
  try {
    const rep = await deleteAdminItem(item.value.Id, deleteDeepPhysical.value)
    showDeleteModal.value = false
    invalidateApiCache('/api/web/home')
    invalidateApiCache('/emby/')
    if (deleteDeepPhysical.value) {
      message.success(`深度删除完成：删除文件 ${rep.deleted_files?.length || 0} 个，空目录 ${rep.deleted_dirs?.length || 0} 个`)
    } else {
      message.success('条目已移除')
    }
    router.back()
  } catch (e: any) {
    if (isPluginDisabledError(e)) {
      mediainfoPluginEnabled.value = false
      message.warning('请先启用 MediaInfoKeeper 插件')
    } else {
      message.error(e.message || '删除失败')
    }
  } finally {
    adminActionBusy.value = false
  }
}

const displayedPeople = computed(() => {
  const people = item.value?.People || []
  return showAllPeople.value ? people : people.slice(0, 20)
})

const posterUrl = computed(() => {
  if (!item.value) return ''
  const tag = item.value.ImageTags?.Primary
  if (tag) return itemImageUrl(item.value.Id, 'Primary', tag, 480)
  if (item.value.SeriesId && item.value.SeriesPrimaryImageTag) {
    return itemImageUrl(item.value.SeriesId, 'Primary', item.value.SeriesPrimaryImageTag, 480)
  }
  return ''
})

const backdropUrl = computed(() => {
  const tags = item.value?.BackdropImageTags
  if (Array.isArray(tags) && tags.length > 0) {
    return itemImageUrl(item.value.Id, 'Backdrop', tags[0], 1280)
  }
  return ''
})

function formatRuntime(ticks?: number): string {
  if (!ticks || ticks <= 0) return ''
  const mins = Math.round(ticks / 1e7 / 60)
  if (mins < 60) return `${mins} 分钟`
  const h = Math.floor(mins / 60)
  const m = mins % 60
  return m > 0 ? `${h}h ${m}m` : `${h}h`
}

const runtimeLabel = computed(() => formatRuntime(item.value?.RunTimeTicks))

const mediaSources = computed<any[]>(() => item.value?.MediaSources || [])

const activeSource = computed<any>(() => {
  if (!mediaSources.value.length) return null
  return mediaSources.value.find((s) => s.Id === activeSourceId.value) || mediaSources.value[0]
})

function sourceLabel(src: any, idx: number): string {
  const full = String(src?.Name || '').trim()
  const prefix = (item.value?.Name || '') + ' - '
  if (full.startsWith(prefix) && full.length > prefix.length) {
    return full.slice(prefix.length)
  }
  if (item.value?.Type === 'Episode') {
    const series = String(item.value?.SeriesName || '').trim()
    const epNum = Number(item.value?.IndexNumber || 0)
    const seasonNum = Math.max(0, Number(item.value?.ParentIndexNumber || 0))
    const seCode = epNum > 0 ? `S${String(seasonNum).padStart(2, '0')}E${String(epNum).padStart(2, '0')}` : ''
    const epPrefix = [series, seCode].filter(Boolean).join(' ') + ' '
    if (epPrefix.trim() && full.startsWith(epPrefix) && full.length > epPrefix.length) {
      return full.slice(epPrefix.length)
    }
  }
  const parts: string[] = []
  const w = Number(src?.Width || 0)
  const h = Number(src?.Height || 0)
  if (w >= 3800 || h >= 2100) parts.push('4K')
  else if (w >= 1900 || h >= 1000) parts.push('1080P')
  else if (w >= 1200 || h >= 700) parts.push('720P')
  if (src?.HDRType && src.HDRType !== 'SDR') parts.push(String(src.HDRType).toUpperCase())
  if (src?.VideoCodec) parts.push(String(src.VideoCodec).toUpperCase())
  if (src?.Size > 0) {
    const gb = src.Size / (1024 * 1024 * 1024)
    parts.push(gb >= 1 ? `${gb.toFixed(1)} GB` : `${(src.Size / (1024 * 1024)).toFixed(0)} MB`)
  }
  return parts.length > 0 ? parts.join(' · ') : `版本 ${idx + 1}`
}

async function selectSource(sourceId: string) {
  if (!item.value || activeSourceId.value === sourceId) return
  activeSourceId.value = sourceId
  externalPlay.value = await apiFetch(
    `/api/web/external-play/${item.value.Id}?media_source_id=${encodeURIComponent(sourceId)}`,
  ).catch(() => externalPlay.value)
}

async function splitVersions() {
  if (!item.value) return
  try {
    await apiFetch(`/emby/Videos/${item.value.Id}/AlternateSources`, { method: 'DELETE' })
    invalidateApiCache('/api/web/home')
    invalidateApiCache('/emby/')
    message.success('已将多版本拆分为独立条目')
    await load()
  } catch (e: any) {
    message.error(e.message || '拆分版本失败')
  }
}

const mediaSpecs = computed(() => {
  const specs: string[] = []
  const src = activeSource.value
  if (!src) return specs
  const w = Number(src.Width || 0)
  const h = Number(src.Height || 0)
  if (w >= 3800 || h >= 2100) specs.push('4K UHD')
  else if (w >= 1900 || h >= 1000) specs.push('1080P')
  else if (w >= 1200 || h >= 700) specs.push('720P')

  if (src.HDRType && src.HDRType !== 'SDR') specs.push(String(src.HDRType).toUpperCase())
  if (src.VideoCodec) specs.push(String(src.VideoCodec).toUpperCase())
  if (src.Container) specs.push(String(src.Container).toUpperCase())
  if (src.Size > 0) {
    const gb = src.Size / (1024 * 1024 * 1024)
    specs.push(gb >= 1 ? `${gb.toFixed(1)} GB` : `${(src.Size / (1024 * 1024)).toFixed(0)} MB`)
  }
  return specs
})

const mediaInfoSummary = computed(() => {
  const out: string[] = []
  const src = activeSource.value
  if (!src) return out
  if (src.Container) out.push(`容器: ${String(src.Container).toUpperCase()}`)
  if (src.Width > 0 && src.Height > 0) out.push(`分辨率: ${src.Width}×${src.Height}`)
  if (src.Bitrate > 0) out.push(`码率: ${(src.Bitrate / 1_000_000).toFixed(1)} Mbps`)
  if (src.Size > 0) {
    const gb = src.Size / (1024 * 1024 * 1024)
    out.push(`大小: ${gb >= 1 ? `${gb.toFixed(2)} GB` : `${(src.Size / (1024 * 1024)).toFixed(0)} MB`}`)
  }
  return out
})

const mediaStreamsList = computed<any[]>(() => {
  const list = activeSource.value?.MediaStreams
  return Array.isArray(list) ? list : []
})

function streamTypeLabel(t?: string): string {
  switch (String(t || '').toLowerCase()) {
    case 'video':
      return '视频'
    case 'audio':
      return '音频'
    case 'subtitle':
      return '字幕'
    default:
      return t || '流'
  }
}

async function copyMediaPath() {
  const path = activeSource.value?.Path
  if (!path) return
  await navigator.clipboard.writeText(path)
  message.success('已复制媒体路径')
}

function episodeThumbUrl(ep: any): string {
  if (ep.ImageTags?.Primary) return itemImageUrl(ep.Id, 'Primary', ep.ImageTags.Primary, 420)
  if (ep.ImageTags?.Thumb) return itemImageUrl(ep.Id, 'Thumb', ep.ImageTags.Thumb, 420)
  return ''
}

const personRoleLabels: Record<string, string> = {
  Actor: '演员',
  Director: '导演',
  Writer: '编剧',
  Producer: '制片人',
  GuestStar: '客串',
  Composer: '作曲',
  Conductor: '指挥',
  Lyricist: '作词',
  Arranger: '编曲',
  Engineer: '工程师',
  Mixer: '混音',
  Performer: '表演者',
  Author: '作者',
  Illustrator: '插画',
  Editor: '剪辑',
  Translator: '翻译',
  Other: '其他',
}

function personRoleLabel(person: any): string {
  const role = String(person?.Role || '').trim()
  if (role) return role
  return personRoleLabels[person?.Type] || person?.Type || ''
}

function personImageUrl(personId: string): string {
  const token = getToken()
  return `/emby/Persons/${encodeURIComponent(personId)}/Images/Primary?maxWidth=185&api_key=${encodeURIComponent(token)}`
}

function personDisplayImageTag(): string {
  return personDetail.value?.ImageTags?.Primary || selectedPerson.value?.PrimaryImageTag || ''
}

function personPremiereDate(): string {
  const raw = String(personDetail.value?.PremiereDate || '').trim()
  if (!raw) return ''
  const match = raw.match(/^(\d{4})-(\d{2})-(\d{2})/)
  if (match) return `${match[1]}-${match[2]}-${match[3]}`
  const parsed = new Date(raw)
  if (!Number.isNaN(parsed.getTime())) return parsed.toISOString().slice(0, 10)
  return raw
}

function personMetaTubeId(): string {
  const ids = personDetail.value?.ProviderIds
  if (!ids || typeof ids !== 'object') return ''
  const direct = ids.MetaTube ?? ids.metatube
  if (direct !== undefined && direct !== null && String(direct).trim()) return String(direct)
  const key = Object.keys(ids).find((k) => k.toLowerCase() === 'metatube')
  const value = key ? ids[key] : ''
  return value !== undefined && value !== null ? String(value).trim() : ''
}

async function loadPersonDetail(personId: string, fallback?: any) {
  personLoading.value = true
  try {
    personDetail.value = await apiFetch(`/emby/persons/${encodeURIComponent(personId)}`)
  } catch (e: any) {
    personDetail.value = fallback ? { Id: fallback.Id, Name: fallback.Name } : { Id: personId }
    message.error(e.message || '加载演员资料失败')
  } finally {
    personLoading.value = false
  }
}

async function openPerson(person: any) {
  if (!person?.Id) return
  selectedPerson.value = person
  personDetail.value = null
  showPersonModal.value = true
  await loadPersonDetail(person.Id, person)
}

async function refreshPersonMetaTube() {
  const personId = personDetail.value?.Id || selectedPerson.value?.Id
  if (!personId) return
  personRefreshing.value = true
  try {
    const res = await apiFetch(`/api/admin/metatube/actors/${encodeURIComponent(personId)}/refresh`, {
      method: 'POST',
      body: JSON.stringify({ force: true }),
    })
    message.success(res.message || (res.refreshed ? 'MetaTube 演员资料已刷新' : '没有可更新的演员资料'))
    await loadPersonDetail(personId, selectedPerson.value)
  } catch (e: any) {
    message.error(e.message || '刷新 MetaTube 演员资料失败')
  } finally {
    personRefreshing.value = false
  }
}

async function load() {
  const id = String(route.params.id || '')
  const uid = auth.user?.Id
  if (!id || !uid) return
  loading.value = true
  loadError.value = ''
  seasons.value = []
  episodes.value = []
  boxsetItems.value = []
  similarItems.value = []
  externalPlay.value = null
  introData.value = null
  missingEpisodes.value = []
  showMissingEpisodes.value = false
  try {
    const [detail, simRes] = await Promise.all([
      apiFetch(`/emby/Users/${uid}/Items/${id}`),
      apiFetch(`/emby/Items/${id}/Similar?Limit=12`).catch(() => ({ Items: [] })),
    ])
    item.value = detail
    activeSourceId.value = detail?.MediaSources?.[0]?.Id || ''
    similarItems.value = simRes?.Items || []

    if (detail?.Type === 'Series') {
      const [sRes, missRes] = await Promise.all([
        apiFetch(`/emby/Shows/${id}/Seasons`),
        getItemMissingEpisodes(id).catch(() => ({ items: [] })),
      ])
      seasons.value = sRes?.Items || []
      const rawMissing = Array.isArray(missRes?.items)
        ? missRes.items
        : Array.isArray(missRes?.Items)
          ? missRes.Items
          : []
      missingEpisodes.value = rawMissing.map(normalizeMissingEpisode)
      if (seasons.value.length > 0) {
        await selectSeason(seasons.value[0].Id)
      }
    } else if (detail?.Type === 'BoxSet') {
      const members = await apiFetch(`/emby/Users/${uid}/Items?ParentId=${encodeURIComponent(id)}&Limit=200`).catch(() => null)
      boxsetItems.value = members?.Items || []
    } else if (detail?.Type === 'Movie' || detail?.Type === 'Episode') {
      const q = activeSourceId.value ? `?media_source_id=${encodeURIComponent(activeSourceId.value)}` : ''
      const [ext, intro] = await Promise.all([
        apiFetch(`/api/web/external-play/${id}${q}`).catch(() => null),
        apiFetch(`/api/web/intro/${id}`).catch(() => null),
      ])
      externalPlay.value = ext
      introData.value = intro
    }
  } catch (e: any) {
    item.value = null
    loadError.value = e?.message || '无法读取该条目的详情，请稍后重试。'
  } finally {
    loading.value = false
  }
}

async function selectSeason(seasonId: string) {
  activeSeasonId.value = seasonId
  const res = await apiFetch(`/emby/Shows/${item.value.Id}/Episodes?SeasonId=${seasonId}`)
  episodes.value = res?.Items || []
}

async function toggleFavorite() {
  const uid = auth.user?.Id
  if (!uid || !item.value) return
  const method = item.value.UserData?.IsFavorite ? 'DELETE' : 'POST'
  item.value.UserData = await apiFetch(`/emby/Users/${uid}/FavoriteItems/${item.value.Id}`, { method })
  invalidateApiCache('/api/web/home')
  invalidateApiCache(`/emby/Users/${uid}/Items`)
}

async function togglePlayed() {
  const uid = auth.user?.Id
  if (!uid || !item.value) return
  const method = item.value.UserData?.Played ? 'DELETE' : 'POST'
  item.value.UserData = await apiFetch(`/emby/Users/${uid}/PlayedItems/${item.value.Id}`, { method })
  invalidateApiCache('/api/web/home')
  invalidateApiCache(`/emby/Users/${uid}/Items`)
}

async function copyDirectUrl() {
  if (!externalPlay.value?.direct_url) return
  await navigator.clipboard.writeText(externalPlay.value.direct_url)
  message.success('已复制直连播放地址')
}

function onMetadataSaved() {
  invalidateApiCache('/api/web/home')
  invalidateApiCache('/emby/')
  load()
}

watch(() => route.params.id, () => {
  load()
  refreshPluginEnabled()
})
onMounted(() => {
  load()
  refreshPluginEnabled()
})
</script>