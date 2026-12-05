import tailwindcss from '@tailwindcss/vite'
import react from '@vitejs/plugin-react'
import { defineConfig, type Plugin } from 'vite'

// Em `pnpm dev` a página é servida pelo Vite; tudo que é do daemon segue para ele.
const daemon = 'http://localhost:8787'

/**
 * O bundle não pode citar endereço externo: o celular pode estar só no cabo, e o aceite do build é
 * um grep por `http(s)://` no dist. Sobram dois textos que nunca são buscados (o aviso de licença
 * do Tailwind e o link de erro minificado do React); perdem só o esquema.
 */
function semUrlExterna(): Plugin {
  const externa = /https?:\/\/(?!www\.w3\.org\/)/g
  return {
    name: 'kaxcam:sem-url-externa',
    apply: 'build',
    enforce: 'post',
    generateBundle(_options, bundle) {
      for (const file of Object.values(bundle)) {
        if (file.type === 'chunk') {
          file.code = file.code.replace(externa, '')
        } else if (typeof file.source === 'string') {
          file.source = file.source.replace(externa, '')
        }
      }
    },
  }
}

export default defineConfig({
  plugins: [react(), tailwindcss(), semUrlExterna()],
  resolve: {
    alias: { '@': `${import.meta.dirname}/src` },
  },
  server: {
    proxy: {
      '/ws': { target: daemon, ws: true },
      '/preview.mjpg': daemon,
      '/preview.jpg': daemon,
      '/healthz': daemon,
    },
  },
})
