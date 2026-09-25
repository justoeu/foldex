import StarterKit from '@tiptap/starter-kit'
import { CodeBlockLowlight } from '@tiptap/extension-code-block-lowlight'
import Image from '@tiptap/extension-image'
import Placeholder from '@tiptap/extension-placeholder'
import { TextStyle, Color, FontFamily } from '@tiptap/extension-text-style'
import TextAlign from '@tiptap/extension-text-align'
import { noteLowlight } from './noteLowlight'

export function noteEditorExtensions(placeholder: string) {
  return [
    StarterKit.configure({
      link: { openOnClick: false },
      // CodeBlockLowlight replaces StarterKit's plain block, which paints
      // every token with the same color.
      codeBlock: false,
    }),
    CodeBlockLowlight.configure({ lowlight: noteLowlight }),
    Image,
    Placeholder.configure({ placeholder }),
    TextStyle,
    Color,
    FontFamily,
    TextAlign.configure({ types: ['heading', 'paragraph'] }),
  ]
}
