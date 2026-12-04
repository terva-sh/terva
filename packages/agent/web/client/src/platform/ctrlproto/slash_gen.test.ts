import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import { dirname, join } from 'node:path'
import { describe, expect, it } from 'vitest'
import { SLASH_BY_NAME, SLASH_SPECS, formatSlashHelpList } from './slash_gen'

const here = dirname(fileURLToPath(import.meta.url))
const slashGo = readFileSync(join(here, '../../../../../slash/slash.go'), 'utf8')
const appTsx = readFileSync(join(here, '../../app.tsx'), 'utf8')

describe('generated slash command metadata stays in sync with packages/agent/slash', () => {
  it('mirrors every command registered in packages/agent/slash/slash.go', () => {
    const goNames = [...slashGo.matchAll(/Name:\s*"\/([^"]+)"/g)].map((m) => m[1])
    expect(goNames.length).toBeGreaterThan(20)
    expect(SLASH_SPECS.map((s) => s.name)).toEqual(goNames)
  })

  it('exposes canonical metadata and aliases by bare name', () => {
    expect(SLASH_BY_NAME.compact?.desc).toBeTruthy()
    expect(SLASH_BY_NAME.thinking?.aliases).toEqual(['reasoning', 'think'])
    expect(SLASH_BY_NAME.goal?.hint).toContain('<objective>')
  })

  it('covers every canonicalSlash(...) command referenced in app.tsx', () => {
    const wired = [...appTsx.matchAll(/canonicalSlash\('([^']+)'/g)].map((m) => m[1])
    expect(wired.length).toBeGreaterThan(8)
    const missing = wired.filter((name) => !(name in SLASH_BY_NAME))
    expect(missing).toEqual([])
  })

  it('formats /help dynamically from the active command list', () => {
    expect(formatSlashHelpList([{ name: 'compact' }, { name: 'thinking' }, { name: 'help' }])).toBe(
      '/compact, /thinking, /help',
    )
    expect(appTsx).toContain('formatSlashHelpList(slashCommands)')
  })
})
