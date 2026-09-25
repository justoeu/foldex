import { describe, expect, it } from 'vitest'
import { fileUrlWithStoreGeneration, hostOf, looksLikeUrl, safeImageUrl, safeLinkHref, storedImageSrc } from './url'

describe('hostOf', () => {
  it.each([
    ['https://www.example.com/path', 'example.com'],
    ['https://example.com', 'example.com'],
    ['http://sub.example.com:8080/', 'sub.example.com'],
    ['not a url', ''],
    ['', ''],
  ])('%j → %j', (input, expected) => {
    expect(hostOf(input)).toBe(expected)
  })
})

describe('looksLikeUrl', () => {
  it.each([
    ['https://example.com', true],
    ['http://example.com/path?q=1', true],
    ['example.com', true],
    ['www.github.com/anthropics', true],
    ['ftp://files.example.com/x', true],
    ['  https://example.com  ', true],
  ])('accepts URL-shaped %j → %s', (input, expected) => {
    expect(looksLikeUrl(input)).toBe(expected)
  })

  it.each([
    ['', false],
    ['   ', false],
    ['hello world', false],     // whitespace
    ['multi\nline', false],     // newlines
    ['just a word', false],     // no dot, has spaces
    ['hello', false],            // single word, no dot
    ['42', false],               // plain number
    ['mailto:foo@bar.com', false], // non-web scheme
    ['tel:+5511999999999', false],
    ['javascript:alert(1)', false], // not http/https/ftp/file
  ])('rejects %j → %s', (input, expected) => {
    expect(looksLikeUrl(input)).toBe(expected)
  })
})

describe('safeImageUrl', () => {
  it.each([
    ['https://example.com/icon.png', 'https://example.com/icon.png'],
    ['https://opengraph.githubassets.com/abc/foldex', 'https://opengraph.githubassets.com/abc/foldex'],
    ['http://example.com/x.jpg', 'https://example.com/x.jpg'],
    ['http://www.dropitbrand.com/cdn/shop/files/seo-image.png?v=1749688874', 'https://www.dropitbrand.com/cdn/shop/files/seo-image.png?v=1749688874'],
    ['HTTP://CDN.EXAMPLE/X.PNG', 'https://CDN.EXAMPLE/X.PNG'],
    ['HTTPS://EXAMPLE.COM/X', 'HTTPS://EXAMPLE.COM/X'], // case-insensitive scheme
    ['/static/icon.png', '/static/icon.png'],           // site-relative
    ['  https://example.com  ', 'https://example.com'], // trim
    ['blob:https://example.com/abc', 'blob:https://example.com/abc'],
    ['blob:http://localhost/uuid', 'blob:http://localhost/uuid'],
    ['blob:preview', 'blob:preview'], // createObjectURL mock shape used in dialog tests
  ])('accepts %j', (input, expected) => {
    expect(safeImageUrl(input)).toBe(expected)
  })

  it.each([
    [null],
    [undefined],
    [''],
    ['   '],
    ['javascript:alert(1)'],         // the actual XSS vector
    ['JAVASCRIPT:alert(1)'],         // case-insensitive
    ['data:image/png;base64,AAAA'],  // data URI — could exfil via decoded blob
    ['file:///etc/passwd'],          // local file
    ['vbscript:msgbox(1)'],
    ['relative/no/slash.png'],       // not absolute, not site-relative
    ['example.com/icon.png'],        // missing scheme — ambiguous
    ['//cdn.example.com/x.png'],     // protocol-relative deliberately rejected (consumer should pick a scheme)
    ['https:javascript:alert(1)'],   // chimera — `new URL` accepts but no `//` after scheme, regex blocks
    ['\tjavascript:alert(1)'],       // leading tab (trim removes it then regex rejects)
    ['JavaScript:alert(1)'],         // mixed-case javascript scheme
    ['%6Aavascript:alert(1)'],       // URL-encoded scheme prefix
    ['blob:'],                       // parseable but empty — not a resource
    ['data:blob:https://example.com/abc'],
  ])('rejects %j', (input) => {
    expect(safeImageUrl(input as never)).toBeUndefined()
  })
})

describe('storedImageSrc', () => {
  // Stricter than safeImageUrl, which still accepts any https host. Library
  // surfaces paint only a stored file or a blob the user just picked.
  it.each([
    ['/api/files/images/1.png', '/api/files/images/1.png'],
    ['/api/files/screenshots/1.jpg?fx=2', '/api/files/screenshots/1.jpg?fx=2'],
    ['/api/files/favicons/9.ico?w=1&fx=3', '/api/files/favicons/9.ico?w=1&fx=3'],
    ['  /api/files/images/1.png  ', '/api/files/images/1.png'],
    ['blob:https://example.com/abc', 'blob:https://example.com/abc'],
    ['blob:preview', 'blob:preview'],
  ])('accepts %j', (input, expected) => {
    expect(storedImageSrc(input)).toBe(expected)
  })

  it.each([
    [null],
    [undefined],
    [''],
    ['   '],
    ['https://cdn.example/a.png'],
    ['http://cdn.example/a.png'],
    ['https://opengraph.githubassets.com/abc/foldex'],
    ['https://example.com/api/files/images/1.png'],
    ['/static/icon.png'],
    ['/api/files'],
    ['/api/files-evil/1.png'],
    ['//cdn.example.com/x.png'],
    ['javascript:alert(1)'],
    ['data:image/png;base64,AAAA'],
    ['blob:'],
  ])('rejects %j', (input) => {
    expect(storedImageSrc(input as never)).toBeUndefined()
  })
})

describe('safeLinkHref', () => {
  // The helper is stricter than safeImageUrl: NO site-relative paths (only
  // absolute http(s)). The LinkDialog "open in browser" link must always be
  // a navigable absolute URL.
  it.each([
    ['http://example.com', 'http://example.com'],
    ['https://example.com/path', 'https://example.com/path'],
    ['HTTPS://EXAMPLE.com', 'HTTPS://EXAMPLE.com'],
    ['  https://example.com  ', 'https://example.com'],
  ])('accepts %j', (input, expected) => {
    expect(safeLinkHref(input)).toBe(expected)
  })

  it.each([
    [null],
    [undefined],
    [''],
    ['   '],
    ['javascript:alert(1)'],
    ['data:text/html,<script>alert(1)</script>'],
    ['file:///etc/passwd'],
    ['vbscript:msgbox(1)'],
    ['mailto:a@b.c'],
    ['tel:+5511'],
    ['/site-relative'],          // safeLinkHref rejects site-relative — safeImageUrl accepts
    ['//cdn.example.com'],
    ['example.com'],
  ])('rejects %j', (input) => {
    expect(safeLinkHref(input as never)).toBeUndefined()
  })
})

describe('fileUrlWithStoreGeneration', () => {
  it('leaves the url alone until the store has recovered once', () => {
    expect(fileUrlWithStoreGeneration('/api/files/screenshots/1.jpg', 0)).toBe('/api/files/screenshots/1.jpg')
    expect(fileUrlWithStoreGeneration(undefined, 1)).toBeUndefined()
  })

  it('cache-busts only local file proxy urls after a recovery', () => {
    expect(fileUrlWithStoreGeneration('/api/files/screenshots/1.jpg', 2)).toBe('/api/files/screenshots/1.jpg?fx=2')
    expect(fileUrlWithStoreGeneration('/api/files/notes/a.png?w=1', 1)).toBe('/api/files/notes/a.png?w=1&fx=1')
    expect(fileUrlWithStoreGeneration('https://cdn.example/og.png', 3)).toBe('https://cdn.example/og.png')
  })
})
