<script setup>
// Adapted from shadcn-vue ToggleGroup, backed by reka-ui.
import { ToggleGroupRoot } from 'reka-ui'
import { cn } from '../../lib/utils'

const props = defineProps({
  type: { type: String, default: 'single' },
  modelValue: { type: [String, Array], default: '' },
  class: { type: null, default: '' },
})
const emit = defineEmits(['update:modelValue'])

function onUpdate(value) {
  if (props.type === 'single' && !value) return
  emit('update:modelValue', value)
}
</script>

<template>
  <ToggleGroupRoot data-slot="toggle-group" :type="type" :model-value="modelValue" :roving-focus="true"
    :class="cn('inline-flex w-fit items-center gap-1 rounded-lg bg-muted p-1', props.class)"
    @update:model-value="onUpdate">
    <slot />
  </ToggleGroupRoot>
</template>
