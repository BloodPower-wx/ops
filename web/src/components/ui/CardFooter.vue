<script setup>
import { cn } from '../../lib/utils'

const props = defineProps({ class: { type: null, default: '' } })
</script>

<template>
  <div data-slot="card-footer" :class="cn('flex items-center px-6', props.class)"><slot /></div>
</template>
