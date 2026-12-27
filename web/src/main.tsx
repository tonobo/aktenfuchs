import { QueryClientProvider } from '@tanstack/react-query'
import { RouterProvider } from '@tanstack/react-router'
import { StrictMode } from 'react'
import { createRoot } from 'react-dom/client'
import { registerServiceWorker } from '@/app/pwa'
import { queryClient, watchUser } from '@/app/session'
import { watchTheme } from '@/app/theme'
import { initI18n } from '@/i18n'
import { router } from '@/router'
import { Toaster } from '@/ui'
import '@/styles.css'

watchTheme()
watchUser()
await initI18n()

const root = document.getElementById('root')
if (root) {
  createRoot(root).render(
    <StrictMode>
      <QueryClientProvider client={queryClient}>
        <RouterProvider router={router} />
        <Toaster />
      </QueryClientProvider>
    </StrictMode>,
  )
  registerServiceWorker()
}
