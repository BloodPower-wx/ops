<script setup>
import { computed, ref } from 'vue'
import UiIcon from './UiIcon.vue'
import Button from './components/ui/Button.vue'

const root = document.documentElement
const theme = ref(root.dataset.theme === 'dark' ? 'dark' : 'light')
const nextThemeLabel = computed(() => theme.value === 'dark' ? '亮色' : '暗色')

function toggleTheme() {
  theme.value = theme.value === 'dark' ? 'light' : 'dark'
  root.dataset.theme = theme.value
  try { localStorage.setItem('jar-ops-theme', theme.value) } catch {}
}
</script>

<template>
  <Button variant="ghost" size="icon" class="shrink-0"
    :aria-label="'切换为' + nextThemeLabel + '主题'" :title="'切换为' + nextThemeLabel + '主题'" @click="toggleTheme">
    <UiIcon :name="theme === 'dark' ? 'sun' : 'moon'" :size="17" />
  </Button>
</template>
