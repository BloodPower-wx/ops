<script setup>
import { cn } from '../../lib/utils'

const props = defineProps({ class: { type: null, default: '' } })
</script>

<template>
  <td data-slot="table-cell" :class="cn('align-middle', props.class)"><slot /></td>
</template>
