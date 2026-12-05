#!/usr/bin/env node

// Regenerate THIRD_PARTY_NOTICES.md from go.mod, the Go module cache,
// web/node_modules, and the vendored font license files. The npm package list
// is the production bundle inventory captured from Vite's emitted chunks.
import { execFileSync } from 'node:child_process'
import { existsSync, readFileSync, writeFileSync } from 'node:fs'
import { dirname, join, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'

const root = resolve(dirname(fileURLToPath(import.meta.url)), '..')
const goMod = readFileSync(join(root, 'go.mod'), 'utf8')
const moduleCache = execFileSync('go', ['env', 'GOMODCACHE'], { encoding: 'utf8' }).trim()
const licenseNames = ['LICENSE', 'LICENSE.txt', 'LICENSE.md', 'COPYING', 'COPYING.txt']

const goLicenses = new Map([
  ['github.com/coder/websocket', 'MIT'],
  ['github.com/dustin/go-humanize', 'MIT'],
  ['github.com/google/uuid', 'BSD-3-Clause'],
  ['github.com/mattn/go-isatty', 'MIT'],
  ['github.com/ncruces/go-strftime', 'MIT'],
  ['github.com/remyoudompheng/bigfft', 'BSD-3-Clause'],
  ['golang.org/x/sys', 'BSD-3-Clause'],
  ['modernc.org/sqlite', 'BSD-3-Clause'],
  ['modernc.org/libc', 'BSD-3-Clause'],
  ['modernc.org/mathutil', 'BSD-3-Clause'],
  ['modernc.org/memory', 'BSD-3-Clause'],
])

// Packages listed here are present in the production build's emitted chunks.
// Type packages and build/test tools are omitted because Vite erases them.
const bundledNpmPackages = [
  'colord', 'earcut', 'eventemitter3', 'ismobilejs', 'parse-svg-path',
  'pixi-filters', 'pixi.js', 'react', 'react-dom', 'scheduler', 'tiny-lru',
]

function findLicense(dir) {
  for (const name of licenseNames) {
    const candidate = join(dir, name)
    if (existsSync(candidate)) return { name, text: readFileSync(candidate, 'utf8').trim() }
  }
  throw new Error(`No license file found in ${dir}`)
}

function fenced(text) {
  return `\`\`\`text\n${text}\n\`\`\``
}

function parseGoModules(text) {
  const modules = [...text.matchAll(/^\s*([^\s()]+)\s+(v[^\s]+)(?:\s+\/\/.*)?$/gm)]
    .map(([, name, version]) => ({ name, version }))
  for (const { name } of modules) {
    if (!goLicenses.has(name)) throw new Error(`No Go license mapping for module ${name}`)
  }
  return modules.sort((a, b) => a.name.localeCompare(b.name))
}

const sections = [
  '# Third-Party Notices',
  '',
  'The following third-party components are included in the `agent-office` binary or the `web/dist` bundle. Each component remains under its listed license.',
  '',
  '## Go modules',
  '',
]

for (const { name, version } of parseGoModules(goMod)) {
  const dir = join(moduleCache, `${name}@${version}`)
  const license = findLicense(dir)
  sections.push(`### ${name} ${version} — ${goLicenses.get(name)}`, '', `License source: \`${name}@${version}/${license.name}\`.`, '', fenced(license.text), '')
  const bundledNotices = join(dir, 'LICENSE-3RD-PARTY.md')
  if (existsSync(bundledNotices)) {
    sections.push(`Additional inherited notices from \`${name}@${version}/LICENSE-3RD-PARTY.md\`:`, '', fenced(readFileSync(bundledNotices, 'utf8').trim()), '')
  }
}

const goVersion = execFileSync('go', ['env', 'GOVERSION'], { encoding: 'utf8' }).trim()
const goRoot = execFileSync('go', ['env', 'GOROOT'], { encoding: 'utf8' }).trim()
const goLicensePath = [join(goRoot, 'LICENSE'), join(goRoot, '..', 'LICENSE')].find(existsSync)
if (!goLicensePath) throw new Error(`No Go standard library license found in ${goRoot} or its parent`)
const goStandardLicense = readFileSync(goLicensePath, 'utf8').trim()
const goLicenseSource = goLicensePath === join(goRoot, 'LICENSE')
  ? '$(go env GOROOT)/LICENSE'
  : '$(dirname "$(go env GOROOT)")/LICENSE'
sections.push(
  `## Go standard library ${goVersion} — BSD-3-Clause`,
  '',
  `License source: \`${goLicenseSource}\`.`,
  '',
  fenced(goStandardLicense),
  '',
)

sections.push('## npm packages in `web/dist`', '')
for (const name of bundledNpmPackages) {
  const dir = join(root, 'web', 'node_modules', name)
  const pkg = JSON.parse(readFileSync(join(dir, 'package.json'), 'utf8'))
  const license = findLicense(dir)
  sections.push(`### ${name} ${pkg.version} — ${pkg.license}`, '', `License source: \`web/node_modules/${name}/${license.name}\`.`, '', fenced(license.text), '')
}

sections.push('## Fonts', '')
const fonts = [
  {
    name: 'JetBrains Mono', version: 'v2.304', files: 'JetBrainsMono-Regular.woff2, JetBrainsMono-Medium.woff2, JetBrainsMono-Bold.woff2',
    source: 'https://github.com/JetBrains/JetBrainsMono', licenseFile: 'OFL-JetBrainsMono.txt',
  },
  {
    name: 'Press Start 2P', version: 'Google Fonts CDN v16', files: 'PressStart2P-Latin.woff2, PressStart2P-Cyrillic.woff2',
    source: 'https://fonts.google.com/specimen/Press+Start+2P', licenseFile: 'OFL-PressStart2P.txt',
  },
]
for (const font of fonts) {
  const licensePath = join(root, 'web', 'public', 'fonts', font.licenseFile)
  sections.push(`### ${font.name} ${font.version} — SIL Open Font License 1.1`, '', `Files: \`${font.files}\`. Source: ${font.source}. License source: \`web/public/fonts/${font.licenseFile}\`.`, '', fenced(readFileSync(licensePath, 'utf8').trim()), '')
}

writeFileSync(join(root, 'THIRD_PARTY_NOTICES.md'), `${sections.join('\n').trimEnd()}\n`.replace(/[\t ]+$/gm, ''))
