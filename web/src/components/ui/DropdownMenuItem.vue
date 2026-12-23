<script setup>
import { DropdownMenuItem as MenuItem } from 'reka-ui'

defineProps({ destructive: Boolean })
</script>

<template>
  <MenuItem data-slot="dropdown-menu-item"
    class="flex select-none items-center gap-2 rounded-sm px-2 py-1.5 text-sm outline-none data-[highlighted]:bg-accent data-[disabled]:pointer-events-none data-[disabled]:opacity-50"
    :class="{ 'text-destructive': destructive }">
    <slot />
  </MenuItem>
</template>
