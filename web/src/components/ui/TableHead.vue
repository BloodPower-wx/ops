<script setup>
import { cn } from '../../lib/utils'

const props = defineProps({ class: { type: null, default: '' } })
</script>

<template>
  <th data-slot="table-head" :class="cn('text-left align-middle font-medium', props.class)"><slot /></th>
</template>
