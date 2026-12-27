import { createMemoryHistory, createRootRoute, createRoute, createRouter, Outlet, RouterProvider, type RouteComponent } from '@tanstack/react-router'
import { act } from '@testing-library/react'
import { renderWithApp } from '@/test/mock-server'
import { Toaster } from '@/ui'

/** For tests: shows one page at `url`, with the same route ids as the app. Other addresses only change the location. */
export async function renderPage(paths: string[], Page: RouteComponent, url: string) {
  const root = createRootRoute({ component: () => <><Outlet /><Toaster /></>, notFoundComponent: () => null })
  const app = createRoute({ getParentRoute: () => root, id: 'app', component: Outlet })
  const routes = paths.map((path) => createRoute({ getParentRoute: () => app, path, validateSearch: (s: Record<string, unknown>) => s, component: Page }))
  const router = createRouter({ routeTree: root.addChildren([app.addChildren(routes)]), history: createMemoryHistory({ initialEntries: [url] }) })
  await router.load()
  await act(() => renderWithApp(<RouterProvider router={router as never} />))
  return router
}
