import { ref } from 'vue'

export type ThemePref = '' | 'light' | 'dark'

export const themePref = ref<ThemePref>('')

function systemDark(): boolean {
  return !!(window.matchMedia && window.matchMedia('(prefers-color-scheme: dark)').matches)
}

export function readThemePref(): ThemePref {
  const v = localStorage.getItem('yp_theme')
  if (v === 'dark' || v === '深色') return 'dark'
  if (v === 'light' || v === '浅色') return 'light'
  return ''
}

export function applyTheme(pref: ThemePref = themePref.value, defaultTheme: string = 'system') {
  themePref.value = pref
  let dark: boolean
  if (pref === 'dark') dark = true
  else if (pref === 'light') dark = false
  else if (defaultTheme === 'dark') dark = true
  else if (defaultTheme === 'light') dark = false
  else dark = systemDark()
  document.documentElement.classList.toggle('dark', dark)
  document.documentElement.style.colorScheme = dark ? 'dark' : 'light'
  const meta = document.querySelector('meta[name="theme-color"]')
  if (meta) meta.setAttribute('content', dark ? '#101820' : '#F7FAFA')
}

export function setTheme(pref: ThemePref) {
  if (pref === '') localStorage.removeItem('yp_theme')
  else localStorage.setItem('yp_theme', pref)
  applyTheme(pref)
}

export function toggleTheme() {
  const currentlyDark = document.documentElement.classList.contains('dark')
  setTheme(currentlyDark ? 'light' : 'dark')
}

export function initTheme() {
  const pref = readThemePref()
  applyTheme(pref)
  if (window.matchMedia) {
    const mq = window.matchMedia('(prefers-color-scheme: dark)')
    mq.addEventListener?.('change', () => {
      if (themePref.value === '') applyTheme('')
    })
  }
}
