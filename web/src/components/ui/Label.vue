<script setup>
import { Primitive } from 'reka-ui'
import { cn } from '../../lib/utils'

const props = defineProps({ class: { type: null, default: '' } })
</script>

<template>
  <Primitive as="label" data-slot="label"
    :class="cn('flex select-none items-center gap-1.5 text-sm font-medium leading-none peer-disabled:cursor-not-allowed peer-disabled:opacity-50', props.class)">
    <slot />
  </Primitive>
</template>
