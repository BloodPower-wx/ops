<script setup>
import UiIcon from '../../UiIcon.vue'
import { cn } from '../../lib/utils'

defineOptions({ inheritAttrs: false })

const props = defineProps({ class: { type: null, default: '' } })
const model = defineModel({ type: String, default: '' })
</script>

<template>
  <div class="relative">
    <select v-bind="$attrs" v-model="model" data-slot="native-select"
      :class="cn('h-9 w-full appearance-none rounded-md border border-solid border-input bg-background px-3 pr-8 text-sm text-foreground shadow-xs transition-colors disabled:cursor-not-allowed disabled:opacity-50', props.class)">
      <slot />
    </select>
    <UiIcon name="down" :size="14"
      class="pointer-events-none absolute right-2.5 top-1/2 -translate-y-1/2 text-muted-foreground" />
  </div>
</template>
