<script setup>
// Adapted from shadcn-vue Dialog, backed by reka-ui.
import { DialogRoot } from 'reka-ui'

defineProps({ open: Boolean })
const emit = defineEmits(['update:open'])
</script>

<template>
  <DialogRoot :open="open" @update:open="emit('update:open', $event)"><slot /></DialogRoot>
</template>
