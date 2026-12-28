// i18next accepts a key alone or a key with options, never an explicit undefined.
export type Translate = {
  (key: string): string
  (key: string, options: Record<string, unknown>): string
}
