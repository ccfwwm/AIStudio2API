<script setup lang="ts">
import { computed, onMounted, onUnmounted, ref, watch } from 'vue'
import { useRoute } from 'vue-router'
import { useConsole } from '@/console'
import { failureText } from '../request'
import { modelMatches } from '../catalog'
import { downloadMedia, getMediaTask, readImage, submitImageTask, type MediaTask } from './api'
import MediaURL from './MediaURL.vue'

const route = useRoute()
const catalog = useConsole()
const models = computed(() =>
  catalog.models.value.filter((m) => /gemini-3(?:\.1-flash|-pro)-image/.test(m.id)),
)
const selected = ref(typeof route.query.model === 'string' ? route.query.model : '')
const model = computed(() => models.value.find((m) => m.id === selected.value) ?? models.value[0])
watch(
  [models, () => route.query.model],
  () => {
    const requested = typeof route.query.model === 'string' ? route.query.model : selected.value
    selected.value =
      models.value.find((m) => modelMatches(m, requested))?.id ?? models.value[0]?.id ?? ''
  },
  { immediate: true },
)
const resolutions = computed(
  () => model.value?.capability_options?.image_output_resolutions ?? ['1K'],
)
const ratios = computed(() => model.value?.capability_options?.image_aspect_ratios ?? ['1:1'])
const resolution = ref('1K')
const ratio = ref('1:1')
const prompt = ref('')
const format = ref('url')
const images = ref<{ b64_json: string; mime_type: string }[]>([])
const tasks = ref<MediaTask[]>([])
const busy = ref(false)
const message = ref('')
let timer: ReturnType<typeof setInterval> | undefined
// Scope saved IDs to the configured API key without persisting the key itself.
let storageKey = ''
watch(model, () => {
  if (!resolutions.value.includes(resolution.value)) resolution.value = resolutions.value[0] ?? '1K'
  if (!ratios.value.includes(ratio.value)) ratio.value = ratios.value[0] ?? '1:1'
})
function save(): void {
  if (storageKey) localStorage.setItem(storageKey, JSON.stringify(tasks.value.map((t) => t.id)))
}
async function refresh(): Promise<void> {
  for (const task of tasks.value) {
    if (['failed', 'unknown', 'expired'].includes(task.status)) continue
    if (task.status === 'completed' && task.expires_at && task.expires_at > Date.now() / 1000)
      continue
    try {
      Object.assign(task, await getMediaTask(task.id))
    } catch (error) {
      message.value = failureText(error, '读取任务失败')
    }
  }
}
// Configuration and service status load independently on a hard refresh.
// Wait for the configured key before choosing its task history or authenticating queries.
watch(
  () => catalog.config.value?.proxy_api_key,
  async (configuredKey, _previous, onCleanup) => {
    if (configuredKey === undefined) return
    let active = true
    onCleanup(() => (active = false))
    storageKey = ''
    tasks.value = []
    const key = configuredKey.split(',')[0]!.trim()
    const hash = await crypto.subtle.digest('SHA-256', new TextEncoder().encode(key))
    if (!active) return
    storageKey =
      'aistudio-image-tasks-' +
      Array.from(new Uint8Array(hash), (b) => b.toString(16).padStart(2, '0')).join('')
    try {
      const ids: unknown = JSON.parse(localStorage.getItem(storageKey) ?? '[]')
      if (Array.isArray(ids)) {
        for (const id of ids.slice(0, 100)) {
          if (typeof id !== 'string' || !id.startsWith('img_')) continue
          try {
            const task = await getMediaTask(id)
            if (!active) return
            tasks.value.push(task)
          } catch {
            /* Old task IDs can outlive a restored database. */
          }
        }
      }
    } catch {
      if (active) message.value = '无法恢复本地任务记录'
    }
  },
  { immediate: true },
)
onMounted(() => {
  timer = setInterval(() => void refresh(), 5000)
})
onUnmounted(() => clearInterval(timer))
async function addImages(event: Event): Promise<void> {
  const files = (event.target as HTMLInputElement).files
  if (!files) return
  if (files.length > 16 || Array.from(files).some((f) => f.size > 50 * 1024 * 1024)) {
    message.value = '最多 16 张参考图，单张不超过 50 MiB'
    return
  }
  const result = await Promise.all(
    Array.from(files, async (f) => {
      const image = await readImage(f)
      return { b64_json: image.data, mime_type: image.mimeType }
    }),
  )
  images.value = result
}
async function run(): Promise<void> {
  if (!storageKey || busy.value || !model.value || !prompt.value.trim()) return
  busy.value = true
  message.value = ''
  try {
    const task = await submitImageTask(
      {
        model: model.value.id,
        prompt: prompt.value,
        images: images.value,
        resolution: resolution.value,
        aspect_ratio: ratio.value,
        response_format: format.value,
        n: 1,
      },
      crypto.randomUUID(),
    )
    tasks.value.unshift(task)
    tasks.value = tasks.value.slice(0, 100)
    save()
  } catch (error) {
    message.value = failureText(error, '提交图片任务失败')
  } finally {
    busy.value = false
  }
}
async function download(task: MediaTask, result = false): Promise<void> {
  const path = `/v1/images/tasks/${encodeURIComponent(task.id)}/${result ? 'result' : 'content'}`
  const blob = await downloadMedia(path)
  const url = URL.createObjectURL(blob)
  const extensions: Record<string, string> = {
    'image/jpeg': 'jpg',
    'image/png': 'png',
    'image/webp': 'webp',
  }
  const link = document.createElement('a')
  link.href = url
  link.download = `${task.id}.${result ? 'json' : (extensions[blob.type] ?? 'bin')}`
  link.click()
  window.setTimeout(() => URL.revokeObjectURL(url), 1000)
}
</script>

<template>
  <main class="async-images">
    <h1>Gemini 图片生成</h1>
    <form class="composer" @submit.prevent="run">
      <label
        >模型<select v-model="selected">
          <option v-for="m in models" :key="m.id" :value="m.id">{{ m.name }}</option>
        </select></label
      >
      <label
        >分辨率<select v-model="resolution">
          <option v-for="r in resolutions" :key="r">{{ r }}</option>
        </select></label
      >
      <label
        >比例<select v-model="ratio">
          <option v-for="r in ratios" :key="r">{{ r }}</option>
        </select></label
      >
      <label
        >结果格式<select v-model="format">
          <option value="url">URL</option>
          <option value="b64_json">Base64</option>
          <option value="both">URL + Base64</option>
        </select></label
      >
      <label class="wide"
        >提示词<textarea
          v-model="prompt"
          required
          rows="4"
          placeholder="描述希望生成的图片"
        ></textarea>
      </label>
      <label class="wide"
        >参考图片<input type="file" accept="image/*" multiple @change="addImages" />{{
          images.length ? `已选择 ${images.length} 张` : ''
        }}</label
      >
      <button
        type="submit"
        ms-button
        class="ms-button-primary"
        :disabled="busy || !model || !prompt.trim()"
      >
        {{ busy ? '提交中…' : '生成图片' }}
      </button>
    </form>
    <p v-if="message" role="alert">{{ message }}</p>
    <p>
      任务在后台生成，刷新页面后可继续查看。文件默认保留 15
      天，以结果显示的到期时间为准；到期文件由清理作业在一小时内删除。
    </p>
    <article v-for="task in tasks" :key="task.id" class="task">
      <p>{{ task.model }} · {{ task.status }} · {{ task.stage }}</p>
      <p v-if="task.error" role="alert">{{ task.error.code }}：{{ task.error.message }}</p>
      <template v-if="task.status === 'completed' && task.url">
        <img :src="task.url" alt="生成的图片" />
        <MediaURL :url="task.url" :expires-at="task.expires_at" />
        <button type="button" ms-button @click="download(task)">下载图片</button>
        <button type="button" ms-button @click="download(task, true)">下载完整结果 JSON</button>
      </template>
      <p v-else-if="task.status === 'expired'">结果已过期</p>
      <small>{{ task.id }}</small>
    </article>
  </main>
</template>

<style scoped>
.async-images {
  flex: 1;
  overflow: auto;
  padding: 24px;
}
.composer {
  display: flex;
  flex-wrap: wrap;
  gap: 16px;
}
label {
  display: flex;
  flex-direction: column;
  gap: 6px;
}
select,
textarea {
  padding: 10px;
  border: 1px solid var(--color-v3-outline);
  border-radius: 8px;
  background: var(--color-v3-surface);
  color: inherit;
}
.wide {
  width: 100%;
}
.task {
  margin-top: 24px;
  padding: 16px;
  border: 1px solid var(--color-v3-outline);
  border-radius: 12px;
}
.task img {
  display: block;
  max-width: 100%;
  max-height: 640px;
  object-fit: contain;
}
.task small {
  display: block;
  margin-top: 8px;
  overflow-wrap: anywhere;
}
</style>
