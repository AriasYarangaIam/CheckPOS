/**
 * Base del API para el despliegue (camino Vercel más PaaS).
 *
 * Por qué existe: la PWA nació con el API en el mismo origen, así que cada llamada usa una ruta
 * relativa (`/sales`, `/fiado-accounts`, …). Con la PWA en Vercel y el API en un PaaS, esa ruta
 * relativa apunta al host equivocado. La base sale de `VITE_API_BASE_URL` en el build, y sin
 * variable todo sigue exactamente como antes: rutas relativas y origen único.
 *
 * Una base inválida se ignora en lugar de romper el arranque: un error de tipos en la variable
 * de entorno no puede dejar al cajero con una pantalla en blanco.
 */

/** Nombre de la variable de build que define la base (vacía = mismo origen). */
export const API_BASE_ENV = 'VITE_API_BASE_URL'

/**
 * Deja la base en la forma que esperan los llamadores: sin barras finales, para que
 * `/sales` no se concatene como `//sales`, y vacía cuando el valor no es una URL absoluta.
 */
export function normalizeApiBase(raw: string | undefined): string {
  const value = (raw ?? '').trim()
  if (value === '') return ''

  const withoutTrailingSlash = value.replace(/\/+$/, '')
  if (withoutTrailingSlash === '' || !/^https?:\/\/[^/\s]+/i.test(withoutTrailingSlash)) return ''

  return withoutTrailingSlash
}

/** Base del API de este build: vacía cuando la aplicación se sirve desde el mismo origen. */
export function apiBase(): string {
  return normalizeApiBase(import.meta.env.VITE_API_BASE_URL as string | undefined)
}

/**
 * Compone una ruta del API sobre la base indicada. Es la forma explícita que usan las pruebas y
 * los módulos que reciben la base por parámetro.
 */
export function apiUrl(base: string, path: string): string {
  return `${base}${path}`
}
