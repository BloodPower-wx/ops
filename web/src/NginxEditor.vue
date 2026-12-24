<script setup>
import { onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { basicSetup } from 'codemirror'
import { Decoration, EditorView, keymap } from '@codemirror/view'
import { Compartment, EditorState, Prec, StateEffect, StateField } from '@codemirror/state'
import { HighlightStyle, StreamLanguage, syntaxHighlighting, foldAll, unfoldAll, foldedRanges, unfoldEffect } from '@codemirror/language'
import { gotoLine } from '@codemirror/search'
import { nginx } from '@codemirror/legacy-modes/mode/nginx'
import { tags } from '@lezer/highlight'
import { blockSnippetEdit } from './nginxConf.js'

const props = defineProps({
  modelValue: { type: String, default: '' },
  errorLine: { type: Number, default: null },
  readonly: Boolean,
})
const emit = defineEmits(['update:modelValue', 'cursor', 'save'])

const host = ref(null)
const editableCompartment = new Compartment()
let view
let applyingExternal = false

const nginxLanguage = StreamLanguage.define(nginx)

const nginxHighlight = HighlightStyle.define([
  { tag: tags.comment, color: '#86909c', fontStyle: 'italic' },
  { tag: tags.keyword, color: '#1677ff' },
  { tag: [tags.controlKeyword, tags.definitionKeyword], color: '#0f5fd1', fontWeight: '600' },
  { tag: [tags.string, tags.special(tags.string)], color: '#18a058' },
  { tag: [tags.number, tags.integer], color: '#d48806' },
  { tag: [tags.variableName, tags.special(tags.variableName)], color: '#7c3aed' },
  { tag: [tags.operator, tags.compareOperator, tags.punctuation], color: '#4e5969' },
])

const setErrorLine = StateEffect.define()

const errorLineField = StateField.define({
  create: () => Decoration.none,
  update(decorations, transaction) {
    decorations = decorations.map(transaction.changes)
    for (const effect of transaction.effects) {
      if (!effect.is(setErrorLine)) continue
      if (!effect.value) return Decoration.none
      try {
        const line = transaction.state.doc.line(Math.min(Math.max(1, effect.value), transaction.state.doc.lines))
        return Decoration.set([Decoration.line({ class: 'cm-nginx-error-line' }).range(line.from)])
      } catch {
        return Decoration.none
      }
    }
    return decorations
  },
  provide: field => EditorView.decorations.from(field),
})

const setJumpLine = StateEffect.define()
let jumpFlashTimer = null
const jumpLineField = StateField.define({
  create: () => Decoration.none,
  update(decorations, transaction) {
    decorations = decorations.map(transaction.changes)
    for (const effect of transaction.effects) {
      if (!effect.is(setJumpLine)) continue
      if (!effect.value) return Decoration.none
      try {
        const line = transaction.state.doc.line(Math.min(Math.max(1, effect.value), transaction.state.doc.lines))
        return Decoration.set([Decoration.line({ class: 'cm-nginx-jump-line' }).range(line.from)])
      } catch {
        return Decoration.none
      }
    }
    return decorations
  },
  provide: field => EditorView.decorations.from(field),
})

const nginxTheme = EditorView.theme({
  '&': { height: '100%', fontSize: '13px', color: 'var(--ink)', backgroundColor: 'var(--surface)' },
  '&.cm-focused': { outline: 'none' },
  '.cm-scroller': { fontFamily: 'var(--mono)', lineHeight: '1.65' },
  '.cm-content': { padding: '10px 0', caretColor: 'var(--accent)' },
  '.cm-gutters': { backgroundColor: 'var(--soft)', color: 'var(--muted)', border: '0', borderRight: '1px solid var(--line)' },
  '.cm-activeLine': { backgroundColor: 'rgba(22, 119, 255, 0.06)' },
  '.cm-activeLineGutter': { backgroundColor: 'var(--accent-soft)', color: 'var(--accent)' },
  '.cm-foldGutter': { width: '14px' },
  '.cm-selectionBackground, &.cm-focused .cm-selectionBackground, .cm-content ::selection': { backgroundColor: 'var(--accent-soft)' },
  '.cm-matchingBracket': { backgroundColor: 'var(--accent-soft)', outline: '1px solid var(--accent-line)' },
  '.cm-nginx-error-line': { backgroundColor: 'var(--danger-soft)', boxShadow: 'inset 3px 0 0 var(--danger)' },
  '.cm-nginx-jump-line': { backgroundColor: 'var(--accent-soft)', boxShadow: 'inset 3px 0 0 var(--accent)' },
  '.cm-tooltip': { border: '1px solid var(--line-strong)', borderRadius: '6px', boxShadow: 'var(--card-shadow)' },
  '.cm-panels': { backgroundColor: 'var(--soft)', color: 'var(--ink)', borderBottom: '1px solid var(--line)' },
  '.cm-panels input': { border: '1px solid var(--line-strong)', borderRadius: '4px', backgroundColor: 'var(--surface)', color: 'var(--ink)', padding: '2px 6px' },
}, { dark: false })

function cursorInfo(state) {
  const head = state.selection.main.head
  const line = state.doc.lineAt(head)
  return { line: line.number, column: head - line.from + 1 }
}

function buildState(doc) {
  return EditorState.create({
    doc,
    extensions: [
      basicSetup,
      Prec.highest(keymap.of([
        {
          key: 'Mod-s',
          preventDefault: true,
          run: () => {
            emit('save')
            return true
          },
        },
        // 把 Ctrl/Cmd+G 绑定到跳行（默认被查找下一个占用，查找下一个仍有 F3 可用）。
        { key: 'Mod-g', preventDefault: true, run: gotoLine },
      ])),
      nginxLanguage,
      syntaxHighlighting(nginxHighlight),
      nginxTheme,
      errorLineField,
      jumpLineField,
      EditorView.lineWrapping,
      editableCompartment.of(EditorView.editable.of(!props.readonly)),
      EditorView.updateListener.of(update => {
        if (update.docChanged && !applyingExternal) emit('update:modelValue', update.state.doc.toString())
        if (update.selectionSet || update.docChanged) emit('cursor', cursorInfo(update.state))
      }),
    ],
  })
}

function replaceDocument(value) {
  if (!view) return
  const current = view.state.doc.toString()
  if (current === value) return
  const anchor = Math.min(view.state.selection.main.anchor, value.length)
  applyingExternal = true
  try {
    view.dispatch({
      changes: { from: 0, to: current.length, insert: value },
      selection: { anchor },
    })
  } finally {
    applyingExternal = false
  }
}

watch(() => props.modelValue, value => replaceDocument(value ?? ''))
watch(() => props.readonly, value => {
  view?.dispatch({ effects: editableCompartment.reconfigure(EditorView.editable.of(!value)) })
})
watch(() => props.errorLine, line => {
  if (!view) return
  view.dispatch({ effects: setErrorLine.of(line ?? null) })
  if (line) goToLine(line, { focus: false })
})

// goToLine 跳转到指定行：展开包裹目标行的折叠块，置顶显示该行并短暂高亮，便于在长配置里一眼找到目标块。
function goToLine(line, { focus = true } = {}) {
  if (!view) return
  const target = Math.min(Math.max(1, Number(line) || 1), view.state.doc.lines)
  const targetPos = view.state.doc.line(target).from
  const unfoldEffects = []
  const iter = foldedRanges(view.state).iter()
  while (iter.next()) {
    if (iter.value.from <= targetPos && iter.value.to >= targetPos) {
      unfoldEffects.push(unfoldEffect.of({ from: iter.value.from, to: iter.value.to }))
    }
  }
  if (unfoldEffects.length) view.dispatch({ effects: unfoldEffects })
  const info = view.state.doc.line(target)
  view.dispatch({
    selection: { anchor: info.from },
    effects: [EditorView.scrollIntoView(info.from, { y: 'start', yMargin: 12 }), setJumpLine.of(target)],
  })
  if (jumpFlashTimer) clearTimeout(jumpFlashTimer)
  jumpFlashTimer = setTimeout(() => {
    if (view) view.dispatch({ effects: setJumpLine.of(null) })
  }, 1600)
  if (focus) view.focus()
}

// insertText 作为块片段插入到光标所在行的下方并沿用该行缩进，避免从行中间劈开指令。
function insertText(text) {
  if (!view || props.readonly) return
  const { head } = view.state.selection.main
  const lineNumber = view.state.doc.lineAt(head).number
  const { from, to, insert } = blockSnippetEdit(view.state.doc.toString(), lineNumber, text)
  if (!insert) return
  const anchor = from + insert.length
  view.dispatch({
    changes: { from, to, insert },
    selection: { anchor },
    effects: EditorView.scrollIntoView(anchor, { y: 'center' }),
  })
  view.focus()
}

function foldAllBlocks() {
  if (view) foldAll(view)
}

function unfoldAllBlocks() {
  if (view) unfoldAll(view)
}

function focus() {
  view?.focus()
}

defineExpose({ goToLine, insertText, foldAllBlocks, unfoldAllBlocks, focus })

onMounted(() => {
  view = new EditorView({ state: buildState(props.modelValue ?? ''), parent: host.value })
  if (props.errorLine) view.dispatch({ effects: setErrorLine.of(props.errorLine) })
  emit('cursor', cursorInfo(view.state))
})

onBeforeUnmount(() => {
  if (jumpFlashTimer) clearTimeout(jumpFlashTimer)
  view?.destroy()
  view = undefined
})
</script>

<template>
  <div ref="host" class="nginx-editor" :class="{ 'is-readonly': readonly }"></div>
</template>

<style scoped>
.nginx-editor { height: 100%; min-height: 0; overflow: hidden; }
.nginx-editor :deep(.cm-editor) { height: 100%; }
.nginx-editor :deep(.cm-scroller) { overflow: auto; overscroll-behavior: contain; }
</style>
