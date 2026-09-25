import { describe, expect, it } from 'vitest'
import { paintNoteCode } from './noteLowlight'

describe('note code highlighting', () => {
  it('colors keywords and strings instead of leaving the block one color', () => {
    const root = document.createElement('div')
    root.innerHTML = '<pre><code class="language-javascript">const name = "ada"</code></pre>'
    paintNoteCode(root)
    expect(root.querySelector('.hljs-keyword')?.textContent).toBe('const')
    expect(root.querySelector('.hljs-string')?.textContent).toBe('"ada"')
  })

  it('escapes markup that was typed inside a code block', () => {
    const root = document.createElement('div')
    const pre = document.createElement('pre')
    const code = document.createElement('code')
    code.textContent = 'const x = "<img src=x onerror=alert(1)>"'
    pre.append(code)
    root.append(pre)
    paintNoteCode(root)
    expect(root.querySelector('img')).toBeNull()
    expect(code.innerHTML).not.toContain('<img')
    expect(code.textContent).toContain('<img')
  })
})
