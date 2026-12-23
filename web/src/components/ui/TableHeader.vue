<script setup>
import { cn } from '../../lib/utils'

const props = defineProps({ class: { type: null, default: '' } })
</script>

<template>
  <thead data-slot="table-header" :class="cn('', props.class)"><slot /></thead>
</template>
