<script setup>
// Adapted from the right-hand shadcn-vue New York Sheet.
import { DialogContent, DialogOverlay, DialogPortal, DialogRoot } from 'reka-ui'

const props = defineProps({ busy: Boolean })
const emit = defineEmits(['close'])
const trigger = document.activeElement

function guardClose(event) {
  if (props.busy) event.preventDefault()
}

function close(open) {
  if (!open && !props.busy) emit('close')
}

function restoreFocus(event) {
  event.preventDefault()
  if (trigger?.isConnected) trigger.focus()
}
</script>

<template>
  <DialogRoot :open="true" @update:open="close">
    <DialogPortal>
      <DialogOverlay data-slot="sheet-overlay" class="ui-sheet-overlay fixed inset-0 z-50" />
      <DialogContent data-slot="sheet-content" class="ui-sheet fixed inset-y-0 right-0 z-50 flex flex-col bg-background text-foreground"
        @escape-key-down="guardClose" @interact-outside="guardClose" @close-auto-focus="restoreFocus">
        <slot />
      </DialogContent>
    </DialogPortal>
  </DialogRoot>
</template>
