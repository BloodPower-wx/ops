<script setup>
// Adapted from the shadcn-vue New York Dropdown Menu.
import { nextTick, ref } from 'vue'
import { DropdownMenuContent, DropdownMenuPortal, DropdownMenuRoot, DropdownMenuTrigger } from 'reka-ui'

const trigger = ref(null)
let actionAfterClose

function afterClose(action) {
  actionAfterClose = action
}

function onCloseAutoFocus(event) {
  if (!actionAfterClose) return
  const action = actionAfterClose
  actionAfterClose = undefined
  event.preventDefault()
  // The native dialog restores focus to whichever element was focused when it opened.
  trigger.value?.$el?.focus()
  void nextTick(action)
}
</script>

<template>
  <DropdownMenuRoot :modal="false">
    <DropdownMenuTrigger ref="trigger" as-child data-slot="dropdown-menu-trigger"><slot name="trigger" /></DropdownMenuTrigger>
    <DropdownMenuPortal>
      <DropdownMenuContent data-slot="dropdown-menu-content" align="end" :side-offset="5" :collision-padding="8"
        class="ui-menu z-50 max-h-(--reka-dropdown-menu-content-available-height) min-w-40 overflow-auto rounded-md border border-solid border-border bg-popover p-1 text-popover-foreground"
        @close-auto-focus="onCloseAutoFocus">
        <slot :after-close="afterClose" />
      </DropdownMenuContent>
    </DropdownMenuPortal>
  </DropdownMenuRoot>
</template>
