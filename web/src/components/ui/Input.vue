<script setup>
import { cn } from '../../lib/utils'

const props = defineProps({ class: { type: null, default: '' } })
const model = defineModel({ type: [String, Number] })
</script>

<template>
  <input v-model="model" data-slot="input"
    :class="cn('flex h-9 w-full min-w-0 rounded-md border border-solid border-input bg-transparent px-3 py-1 text-sm text-foreground shadow-xs transition-colors placeholder:text-muted-foreground disabled:cursor-not-allowed disabled:opacity-50', props.class)" />
</template>
