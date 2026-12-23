<script setup>
import { DialogContent, DialogOverlay, DialogPortal } from 'reka-ui'
import { cn } from '../../lib/utils'

const props = defineProps({
  class: { type: null, default: '' },
  size: { type: String, default: 'md' },
  busy: Boolean,
})
const sizes = {
  sm: 'max-w-md',
  md: 'max-w-lg',
  lg: 'max-w-2xl',
  xl: 'max-w-4xl',
}

function guardClose(event) {
  if (props.busy) event.preventDefault()
}
</script>

<template>
  <DialogPortal>
    <DialogOverlay data-slot="dialog-overlay" class="fixed inset-0 z-50 bg-[var(--backdrop)]" />
    <DialogContent data-slot="dialog-content"
      :class="cn('relative fixed left-1/2 top-1/2 z-50 grid max-h-[calc(100dvh-2rem)] w-[calc(100vw-2rem)] -translate-x-1/2 -translate-y-1/2 gap-0 overflow-y-auto rounded-xl border border-solid border-border bg-background p-6 shadow-lg outline-none', sizes[size], props.class)"
      @escape-key-down="guardClose" @interact-outside="guardClose">
      <slot />
    </DialogContent>
  </DialogPortal>
</template>
