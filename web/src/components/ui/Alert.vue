<script setup>
import { cva } from 'class-variance-authority'
import { cn } from '../../lib/utils'

const props = defineProps({
  variant: { type: String, default: 'default' },
  role: { type: String, default: 'alert' },
  class: { type: null, default: '' },
})
const variants = cva(
  'relative grid w-full grid-cols-[auto_1fr] items-start gap-x-3 gap-y-1 rounded-lg border border-solid px-4 py-3 text-sm',
  {
    variants: {
      variant: {
        default: 'bg-card text-card-foreground',
        destructive: 'border-destructive/30 bg-destructive/10 text-destructive',
        success: 'border-success/30 bg-success-soft text-success',
      },
    },
    defaultVariants: { variant: 'default' },
  },
)
</script>

<template>
  <div data-slot="alert" :role="props.role" :class="cn(variants({ variant: props.variant }), props.class)"><slot /></div>
</template>
