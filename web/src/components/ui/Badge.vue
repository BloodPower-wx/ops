<script setup>
// Adapted from the shadcn-vue New York Badge.
import { cn } from '../../lib/utils'
import { badgeVariants } from './badgeVariants'

const props = defineProps({
  variant: { type: String, default: 'default' },
  class: { type: null, default: '' },
})
</script>

<template>
  <span data-slot="badge" :class="cn(badgeVariants({ variant: props.variant }), props.class)"><slot /></span>
</template>
