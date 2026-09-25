import { createLowlight, type LanguageFn } from 'lowlight'
import bash from 'highlight.js/lib/languages/bash'
import css from 'highlight.js/lib/languages/css'
import go from 'highlight.js/lib/languages/go'
import javascript from 'highlight.js/lib/languages/javascript'
import json from 'highlight.js/lib/languages/json'
import markdown from 'highlight.js/lib/languages/markdown'
import python from 'highlight.js/lib/languages/python'
import sql from 'highlight.js/lib/languages/sql'
import typescript from 'highlight.js/lib/languages/typescript'
import xml from 'highlight.js/lib/languages/xml'
import yaml from 'highlight.js/lib/languages/yaml'

const javascriptLang = javascript as LanguageFn
const typescriptLang = typescript as LanguageFn
const xmlLang = xml as LanguageFn
const bashLang = bash as LanguageFn
const yamlLang = yaml as LanguageFn
const markdownLang = markdown as LanguageFn
const pythonLang = python as LanguageFn

export const noteLowlight = createLowlight()
noteLowlight.register({
  javascript: javascriptLang,
  js: javascriptLang,
  jsx: javascriptLang,
  typescript: typescriptLang,
  ts: typescriptLang,
  tsx: typescriptLang,
  json: json as LanguageFn,
  bash: bashLang,
  sh: bashLang,
  shell: bashLang,
  go: go as LanguageFn,
  css: css as LanguageFn,
  xml: xmlLang,
  html: xmlLang,
  python: pythonLang,
  py: pythonLang,
  sql: sql as LanguageFn,
  yaml: yamlLang,
  yml: yamlLang,
  markdown: markdownLang,
  md: markdownLang,
})

type HastNode = {
  type: string
  value?: string
  tagName?: string
  properties?: { className?: string[] }
  children?: HastNode[]
}

function escapeText(value: string) {
  return value.replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;')
}

function hastToHtml(node: HastNode): string {
  if (node.type === 'text') return escapeText(node.value ?? '')
  if (node.type === 'root') return (node.children ?? []).map(hastToHtml).join('')
  if (node.type !== 'element' || !node.tagName) return ''
  const classes = node.properties?.className
  const className = Array.isArray(classes) ? classes.filter((name) => name.startsWith('hljs-')).join(' ') : ''
  const open = className ? `<${node.tagName} class="${className}">` : `<${node.tagName}>`
  return open + (node.children ?? []).map(hastToHtml).join('') + `</${node.tagName}>`
}

const languageClass = /^language-([a-z0-9_+#-]+)$/

// Turns a stored <pre><code> into colored tokens. The saved note stays plain
// text plus an optional language class; the spans exist only in the page.
export function paintNoteCode(root: ParentNode) {
  root.querySelectorAll('pre code').forEach((code) => {
    if (!(code instanceof HTMLElement) || code.dataset.fxHl === '1') return
    const text = code.textContent ?? ''
    const named = [...code.classList].map((name) => languageClass.exec(name)?.[1]).find((name) => name && noteLowlight.registered(name))
    const tree = named
      ? noteLowlight.highlight(named, text)
      : noteLowlight.highlightAuto(text)
    code.innerHTML = hastToHtml(tree as HastNode)
    code.dataset.fxHl = '1'
  })
}
