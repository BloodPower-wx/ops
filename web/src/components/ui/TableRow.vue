<script setup>
import { cn } from '../../lib/utils'

const props = defineProps({ class: { type: null, default: '' } })
</script>

<template>
  <tr data-slot="table-row" :class="cn('transition-colors', props.class)"><slot /></tr>
</template>
