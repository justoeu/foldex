import { render } from '@testing-library/react'
import { describe, expect, it } from 'vitest'
import { Favicon } from './Favicon'

const base = {
  url: 'https://news.ycombinator.com/item?id=1',
  title: 'Hacker News',
}

describe('Favicon', () => {
  it('paints a stored file, a cache-busted file, and a blob', () => {
    for (const src of ['/api/files/favicons/1.png', '/api/files/favicons/1.png?fx=2', 'blob:preview'] as const) {
      const { container, unmount } = render(<Favicon link={{ ...base, favicon_url: src }} />)
      expect(container.querySelector('img')).toHaveAttribute('src', src)
      unmount()
    }
  })

  it('does not paint a remote or non-file URL', () => {
    for (const src of [
      'https://opengraph.githubassets.com/abc/foldex',
      'http://cdn.example/fav.ico',
      'https://cdn.example/fav.ico',
      '/static/icon.png',
      'javascript:alert(1)',
    ]) {
      const { container, unmount } = render(<Favicon link={{ ...base, favicon_url: src }} />)
      expect(container.querySelector('img')).toBeNull()
      expect(container.querySelector('.fx-favicon')).toHaveTextContent('N')
      unmount()
    }
  })
})
