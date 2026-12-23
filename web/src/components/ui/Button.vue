<script setup>
// Adapted from the shadcn-vue New York Button.
import { Primitive } from 'reka-ui'
import { cn } from '../../lib/utils'
import { buttonVariants } from './buttonVariants'

const props = defineProps({
  variant: { type: String, default: 'default' },
  size: { type: String, default: 'default' },
  type: { type: String, default: 'button' },
  class: { type: null, default: '' },
})
</script>

<template>
  <Primitive as="button" :type="props.type" data-slot="button" :data-variant="props.variant" :data-size="props.size"
    :class="cn(buttonVariants({ variant: props.variant, size: props.size }), props.class)">
    <slot />
  </Primitive>
</template>
