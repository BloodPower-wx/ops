<script setup>
import { ToggleGroupItem } from 'reka-ui'
import { cn } from '../../lib/utils'

const props = defineProps({ class: { type: null, default: '' } })
</script>

<template>
  <ToggleGroupItem data-slot="toggle-group-item" :class="cn(
    'inline-flex items-center justify-center gap-1.5 rounded-md border-0 bg-transparent px-2.5 py-1 text-xs font-medium whitespace-nowrap text-muted-foreground transition-colors outline-none hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring/50 disabled:pointer-events-none disabled:opacity-50 data-[state=on]:bg-background data-[state=on]:text-foreground data-[state=on]:shadow-xs',
    props.class,
  )">
    <slot />
  </ToggleGroupItem>
</template>
