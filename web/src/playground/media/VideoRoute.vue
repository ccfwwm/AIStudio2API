<script setup lang="ts">
import { computed, defineAsyncComponent, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { useConsole } from '@/console'
import { afterTask } from '@/lazy'
import { modelMatches } from '../catalog'
import { pageKindOf, supportsVideo } from './kinds'

const PlaygroundPage = defineAsyncComponent(() => import('../PlaygroundPage.vue').then(afterTask))
const VideoPage = defineAsyncComponent(() => import('./VideoPage.vue').then(afterTask))
const route = useRoute()
const router = useRouter()
const store = useConsole()

// asyncVideo 表示服务端已启用持久化媒体任务，此时视频页使用异步任务界面；否则按官网规则落到 Omni 对话页
const asyncVideo = computed(() => {
  if (!store.status.value?.media_tasks_enabled) return false
  const requested = typeof route.query.model === 'string' ? route.query.model : ''
  if (requested === '') return true
  return store.models.value.some((model) => modelMatches(model, requested) && supportsVideo(model))
})

watch(
  () => store.status.value,
  (status) => {
    if (status !== null && !status.media_tasks_enabled && !asyncVideo.value) {
      void router.replace({
        path: '/prompts/new_chat',
        query: { ...route.query, model: 'omni-featured' },
      })
    }
  },
  { immediate: true },
)

const fallbackToChat = computed(
  () =>
    store.status.value !== null &&
    !store.status.value.media_tasks_enabled &&
    route.query.model !== undefined &&
    pageKindOf(
      store.models.value.find((model) => modelMatches(model, String(route.query.model))),
    ) === 'video',
)
</script>

<template>
  <VideoPage v-if="asyncVideo" />
  <PlaygroundPage v-else-if="!fallbackToChat" />
</template>
