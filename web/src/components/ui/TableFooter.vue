<script setup>
import { cn } from '../../lib/utils'

const props = defineProps({ class: { type: null, default: '' } })
</script>

<template>
  <tfoot data-slot="table-footer" :class="cn('', props.class)"><slot /></tfoot>
</template>
