<script setup>
defineProps({ name: { type: String, required: true }, size: { type: Number, default: 18 } })

const paths = {
  logo: ['m12 2.8 9 5.1-9 5.1-9-5.1 9-5.1Z', 'm3 12 9 5.1 9-5.1M3 16.1l9 5.1 9-5.1'],
  grid: ['M4 4h6v6H4zM14 4h6v6h-6zM4 14h6v6H4zM14 14h6v6h-6z'],
  activity: ['M3 12h4l3-7 4 14 3-7h4'],
  folder: ['M3 7a2 2 0 0 1 2-2h4l2 2h8a2 2 0 0 1 2 2v8a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2Z'],
  file: ['M6 3h8l4 4v14H6V3Z', 'M14 3v4h4'],
  plus: ['M12 5v14M5 12h14'],
  refresh: ['M20 11a8 8 0 1 0-2 6m2-10v4h-4'],
  logout: ['M10 4H5a1 1 0 0 0-1 1v14a1 1 0 0 0 1 1h5m4-4 4-4-4-4m-5 4h9'],
  search: ['M10.8 4a6.8 6.8 0 1 0 0 13.6 6.8 6.8 0 0 0 0-13.6ZM16 16l4.5 4.5'],
  chevron: ['m9 6 6 6-6 6'],
  down: ['m6 9 6 6 6-6'],
  terminal: ['M4 5h16a1 1 0 0 1 1 1v12a1 1 0 0 1-1 1H4a1 1 0 0 1-1-1V6a1 1 0 0 1 1-1Z', 'm7 9 3 3-3 3m6 0h4'],
  server: ['M5 4h14a2 2 0 0 1 2 2v3a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2V6a2 2 0 0 1 2-2Zm0 9h14a2 2 0 0 1 2 2v3a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2v-3a2 2 0 0 1 2-2Z', 'M7 7.5h.01M7 16.5h.01'],
  globe: ['M12 21a9 9 0 1 0 0-18 9 9 0 0 0 0 18Z', 'M3 12h18M12 3c2.5 2.6 3.8 5.6 3.8 9S14.5 18.4 12 21c-2.5-2.6-3.8-5.6-3.8-9S9.5 5.6 12 3Z'],
  box: ['m12 3 8 4.5v9L12 21l-8-4.5v-9L12 3Z', 'm4 7.5 8 4.5 8-4.5M12 12v9M8 5.25l8 4.5'],
  play: ['m8 5 12 7-12 7V5Z'],
  stop: ['M6 6h12v12H6z'],
  more: ['M5 12h.01M12 12h.01M19 12h.01'],
  close: ['m6 6 12 12M18 6 6 18'],
  maximize: ['M8 4H4v4m12-4h4v4m0 8v4h-4M4 16v4h4'],
  minimize: ['M4 8h4V4m12 4h-4V4m0 16v-4h4M8 20v-4H4'],
  trash: ['M4 7h16m-2 0-1 13H7L6 7m3 0V4h6v3m-5 4v5m4-5v5'],
  swap: ['M4 8h15m-4-4 4 4-4 4M20 16H5m4-4-4 4 4 4'],
  eye: ['M2.5 12s3.4-6 9.5-6 9.5 6 9.5 6-3.4 6-9.5 6-9.5-6-9.5-6Z', 'M12 9.5a2.5 2.5 0 1 0 0 5 2.5 2.5 0 0 0 0-5Z'],
  'eye-off': ['m3 3 18 18M10 6.2c.7-.1 1.3-.2 2-.2 6.1 0 9.5 6 9.5 6a15 15 0 0 1-3.2 3.6M6.5 7.7A17 17 0 0 0 2.5 12s3.4 6 9.5 6c1.3 0 2.5-.3 3.5-.7'],
  lock: ['M6 11h12a1 1 0 0 1 1 1v7a1 1 0 0 1-1 1H6a1 1 0 0 1-1-1v-7a1 1 0 0 1 1-1Zm2 0V8a4 4 0 0 1 8 0v3m-4 4v2'],
  arrow: ['M4 12h15m-6-6 6 6-6 6'],
  check: ['m5 12 4 4L19 6'],
  info: ['M12 21a9 9 0 1 0 0-18 9 9 0 0 0 0 18Zm0-10v5m0-8h.01'],
  clock: ['M12 21a9 9 0 1 0 0-18 9 9 0 0 0 0 18Zm0-14v5l3 2'],
  settings: ['M4 7h16M4 12h16M4 17h16', 'M8 5v4m8 1v4m-5 1v4'],
  edit: ['M4 20h4L19 9l-4-4L4 16v4Z', 'm13.5 6.5 4 4'],
  external: ['M14 4h6v6', 'M20 4 10 14', 'M18 13v6a1 1 0 0 1-1 1H5a1 1 0 0 1-1-1V7a1 1 0 0 1 1-1h6'],
  upload: ['M12 16V4m-5 5 5-5 5 5', 'M4 16v3a1 1 0 0 0 1 1h14a1 1 0 0 0 1-1v-3'],
}
</script>

<template>
  <svg :width="size" :height="size" viewBox="0 0 24 24" fill="none" stroke="currentColor"
    :stroke-width="name === 'more' ? 3 : 1.7" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
    <path v-for="path in paths[name]" :key="path" :d="path" />
  </svg>
</template>
