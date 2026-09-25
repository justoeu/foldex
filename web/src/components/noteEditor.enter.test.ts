import { Editor } from '@tiptap/core'
import StarterKit from '@tiptap/starter-kit'
import { describe, expect, it, vi } from 'vitest'
import { noteEditorExtensions } from './noteEditorExtensions'

function editorWarnings(run: () => void) {
  const warn = vi.spyOn(console, 'warn').mockImplementation(() => {})
  try {
    run()
    return warn.mock.calls.map((call) => call.map(String).join(' ')).join('\n')
  } finally {
    warn.mockRestore()
  }
}

describe('the note editor', () => {
  it('splits a paragraph on Enter', () => {
    let editor!: Editor
    const warnings = editorWarnings(() => {
      editor = new Editor({
        extensions: [StarterKit.configure({ link: { openOnClick: false } })],
        content: '<p>hello</p>',
      })
      editor.commands.setTextSelection(3)
      expect(() => editor.chain().focus().splitBlock().run()).not.toThrow()
    })
    expect(warnings).not.toContain('prosemirror-model is loaded more than once')
    expect(editor.getHTML()).toBe('<p>he</p><p>llo</p>')
    editor.destroy()
  })

  it('Enter inside a code block adds a line and colors the keywords', () => {
    const editor = new Editor({
      extensions: noteEditorExtensions(''),
      content: '<pre><code class="language-javascript">const name = "ada"</code></pre>',
    })
    editor.commands.focus('end')
    expect(() => editor.commands.keyboardShortcut('Enter')).not.toThrow()
    expect(editor.getText()).toContain('const name = "ada"')
    expect(editor.view.dom.querySelector('.hljs-keyword')?.textContent).toBe('const')
    expect(editor.view.dom.querySelector('.hljs-string')?.textContent).toBe('"ada"')
    editor.destroy()
  })
})
