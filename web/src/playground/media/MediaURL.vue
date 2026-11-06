<script setup lang="ts">
import { ref } from 'vue'

defineProps<{ url: string; expiresAt?: number | undefined }>()
const copied = ref(false)
async function copy(url: string): Promise<void> {
  await navigator.clipboard.writeText(url)
  copied.value = true
  window.setTimeout(() => (copied.value = false), 2000)
}
</script>

<template>
  <div class="media-url">
    <a :href="url" target="_blank" rel="noopener noreferrer">{{ url }}</a>
    <button type="button" ms-button class="ms-button-borderless" @click="copy(url)">
      {{ copied ? '已复制' : '复制 URL' }}
    </button>
    <small v-if="expiresAt">到期时间：{{ new Date(expiresAt * 1000).toLocaleString() }}</small>
  </div>
</template>

<style scoped>
.media-url {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 8px;
  padding-block: 8px;
  font-size: 13px;
}
.media-url a {
  min-width: 0;
  overflow-wrap: anywhere;
}
.media-url small {
  width: 100%;
  opacity: 0.7;
}
</style>
