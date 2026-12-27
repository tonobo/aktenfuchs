import { createMemoryHistory, createRootRoute, createRoute, createRouter, Outlet, RouterProvider } from '@tanstack/react-router'
import type { ReactNode } from 'react'

/** For tests: a router whose every address shows `ui`, so links and params work. */
export function testRouter(ui: () => ReactNode, path = '/') {
  const root = createRootRoute({ component: Outlet })
  const page = (route: string) => createRoute({ getParentRoute: () => root, path: route, component: () => ui() })
  const router = createRouter({
    routeTree: root.addChildren([page('/'), page('/settings'), page('/settings/$section'), page('/settings/$section/$itemId'), page('$')]),
    history: createMemoryHistory({ initialEntries: [path] }),
  })
  // The app registers its own router type; this one only stands in for it.
  return { router, element: <RouterProvider router={router as never} /> }
}
