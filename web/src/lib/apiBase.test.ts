import { describe, expect, it } from 'vitest'

import { apiBase, apiUrl, normalizeApiBase } from '@/lib/apiBase'

/*
 * Base del API (PR de despliegue, camino Vercel + PaaS).
 *
 * La PWA llama rutas relativas (`/sales`, `/fiado-accounts`, …) y el proxy las resolvía en el
 * mismo origen. Cuando la PWA vive en Vercel y el API en otro host, la base tiene que salir del
 * entorno de build. Lo que se fija acá: sin variable la base es vacía —el comportamiento de
 * origen único no cambia—, una base con barra final no produce `//` y una base relativa o
 * inválida se ignora en lugar de romper el arranque de la aplicación.
 */

describe('normalizeApiBase', () => {
  it('devuelve vacío cuando la variable no está definida o está en blanco', () => {
    expect(normalizeApiBase(undefined)).toBe('')
    expect(normalizeApiBase('')).toBe('')
    expect(normalizeApiBase('   ')).toBe('')
  })

  it('quita las barras finales para que las rutas no viajen con doble barra', () => {
    expect(normalizeApiBase('https://pos-api.up.railway.app/')).toBe('https://pos-api.up.railway.app')
    expect(normalizeApiBase('https://pos-api.up.railway.app///')).toBe('https://pos-api.up.railway.app')
  })

  it('acepta una base absoluta con o sin puerto', () => {
    expect(normalizeApiBase('http://localhost:8080')).toBe('http://localhost:8080')
    expect(normalizeApiBase(' https://api.example.com ')).toBe('https://api.example.com')
  })

  it('ignora un valor que no es una URL absoluta', () => {
    // Una base relativa haría que el navegador resolviera contra el origen de la PWA y el
    // despliegue cruzado fallaría con 404 en lugar de con un error comprensible.
    expect(normalizeApiBase('/api')).toBe('')
    expect(normalizeApiBase('pos-api.railway.app')).toBe('')
  })
})

describe('apiUrl', () => {
  it('compone la ruta sobre la base configurada', () => {
    expect(apiUrl('https://pos-api.up.railway.app', '/sales')).toBe('https://pos-api.up.railway.app/sales')
  })

  it('conserva la ruta relativa cuando no hay base', () => {
    expect(apiUrl('', '/sales')).toBe('/sales')
  })
})

describe('apiBase', () => {
  it('sin variable de entorno devuelve vacío: el origen único sigue funcionando igual', () => {
    expect(apiBase()).toBe('')
  })
})
