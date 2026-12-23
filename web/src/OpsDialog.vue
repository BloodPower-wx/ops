<script setup>
import { onBeforeUnmount, onMounted, ref } from 'vue'

const props = defineProps({
  labelledby: { type: String, required: true },
  variant: { type: String, default: 'modal' },
  busy: Boolean,
})
const emit = defineEmits(['close'])
const dialog = ref(null)

function requestClose() {
  if (!props.busy) emit('close')
}

onMounted(() => dialog.value.showModal())
onBeforeUnmount(() => dialog.value?.close())
</script>

<template>
  <dialog ref="dialog" class="ops-dialog" :class="`dialog-${variant}`" :aria-labelledby="labelledby"
    @cancel.prevent="requestClose" @click.self="requestClose">
    <div class="dialog-content"><slot /></div>
  </dialog>
</template>
