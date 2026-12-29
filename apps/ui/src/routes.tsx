import { ComponentType } from "react";
import { Navigate, Outlet, createBrowserRouter } from "react-router";
import App from "@/App";
import MainLayout from "@/layouts/MainLayout";
import SettingsLayout from "@/layouts/SettingsLayout";
import AdminLayout from "@/layouts/AdminLayout";

// Every page is its own chunk, loaded when its route is first visited.
const page = (load: () => Promise<{ default: ComponentType }>) => async () => ({
  Component: (await load()).default,
});

export const router = createBrowserRouter([
  {
    element: <App />,
    // Blank screen while the first page chunk loads, as AuthRedirect does
    hydrateFallbackElement: <></>,
    children: [
      { path: "/", element: <Navigate to="/login" replace /> },
      { path: "/login", lazy: page(() => import("@/pages/login")) },
      { path: "/register", lazy: page(() => import("@/pages/register")) },
      { path: "/forgot", lazy: page(() => import("@/pages/forgot")) },
      {
        path: "/auth/reset-password",
        lazy: page(() => import("@/pages/auth/reset-password")),
      },
      {
        path: "/auth/verify-email",
        lazy: page(() => import("@/pages/auth/verify-email")),
      },
      {
        element: (
          <MainLayout>
            <Outlet />
          </MainLayout>
        ),
        children: [
          { path: "/dashboard", lazy: page(() => import("@/pages/dashboard")) },
          { path: "/links", lazy: page(() => import("@/pages/links/links")) },
          {
            path: "/links/pinned",
            lazy: page(() => import("@/pages/links/pinned")),
          },
          {
            path: "/collections",
            lazy: page(() => import("@/pages/collections/collections")),
          },
          {
            path: "/collections/:id",
            lazy: page(() => import("@/pages/collections/collection")),
          },
          { path: "/tags", lazy: page(() => import("@/pages/tags/tags")) },
          { path: "/tags/:id", lazy: page(() => import("@/pages/tags/tag")) },
          { path: "/search", lazy: page(() => import("@/pages/search")) },
          // One route for a new chat and an open one, so the page keeps the
          // streaming answer when a new chat gets its URL
          { path: "/chat/:id?", lazy: page(() => import("@/pages/chat")) },
        ],
      },
      { path: "/links/:id", lazy: page(() => import("@/pages/links/link")) },
      { path: "/share", lazy: page(() => import("@/pages/share")) },
      {
        path: "/preserved/:id",
        lazy: page(
          () => import("@/components/Preservation/PreservationPageContent")
        ),
      },
      {
        element: (
          <SettingsLayout>
            <Outlet />
          </SettingsLayout>
        ),
        children: [
          {
            path: "/settings/account",
            lazy: page(() => import("@/pages/settings/account")),
          },
          {
            path: "/settings/preference",
            lazy: page(() => import("@/pages/settings/preference")),
          },
          {
            path: "/settings/password",
            lazy: page(() => import("@/pages/settings/password")),
          },
          {
            path: "/settings/access-tokens",
            lazy: page(() => import("@/pages/settings/access-tokens")),
          },
          {
            path: "/settings/rss-subscriptions",
            lazy: page(() => import("@/pages/settings/rss-subscriptions")),
          },
          {
            path: "/settings/backup",
            lazy: page(() => import("@/pages/settings/backup")),
          },
        ],
      },
      {
        path: "/settings",
        element: <Navigate to="/settings/account" replace />,
      },
      {
        path: "/settings/worker",
        element: <Navigate to="/admin/background-jobs" replace />,
      },
      {
        path: "/settings/background-jobs",
        element: <Navigate to="/admin/background-jobs" replace />,
      },
      {
        element: (
          <AdminLayout>
            <Outlet />
          </AdminLayout>
        ),
        children: [
          {
            path: "/admin/user-administration",
            lazy: page(() => import("@/pages/admin/user-administration")),
          },
          {
            path: "/admin/background-jobs",
            lazy: page(() => import("@/pages/admin/background-jobs")),
          },
          {
            path: "/admin/chat-models",
            lazy: page(() => import("@/pages/admin/chat-models")),
          },
        ],
      },
      {
        path: "/admin",
        element: <Navigate to="/admin/user-administration" replace />,
      },
      {
        path: "/public/collections/:id",
        lazy: page(() => import("@/pages/public/collection")),
      },
      {
        path: "/public/links/:id",
        lazy: page(() => import("@/pages/public/link")),
      },
      {
        path: "/public/preserved/:id",
        lazy: page(
          () => import("@/components/Preservation/PreservationPageContent")
        ),
      },
      { path: "*", element: <Navigate to="/" replace /> },
    ],
  },
]);
