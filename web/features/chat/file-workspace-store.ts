"use client"

import * as React from "react"

export type FileTab = {
  name: string
  path: string
}

type RootState = {
  selected: string | null
  tabs: FileTab[]
}

type WorkspaceState = {
  browserContext?: { sessionId: string; text: string; image?: File }
  pendingPreview?: { agent: string; tab: FileTab }
  roots: Record<string, RootState>
}

type FileWorkspace = WorkspaceState & {
  addBrowserContext: (context: NonNullable<WorkspaceState["browserContext"]>) => void
  clearBrowserContext: () => void
  closeRoot: (root: string) => void
  closeTab: (root: string, path: string) => void
  deleteEntry: (root: string, path: string) => void
  moveEntry: (root: string, path: string, target: string) => void
  openTab: (root: string, tab: FileTab) => void
  previewFile: (agent: string, tab: FileTab) => void
  resolvePreview: (agent: string) => void
  setSelected: (root: string, path: string) => void
}

const emptyRoot: RootState = {
  selected: null,
  tabs: [],
}

const FileWorkspaceContext = React.createContext<FileWorkspace | null>(null)

export function FileWorkspaceProvider({
  children,
}: {
  children: React.ReactNode
}): React.JSX.Element {
  const [state, setState] = React.useState<WorkspaceState>({
    roots: {},
  })
  const actions = React.useMemo<Omit<FileWorkspace, keyof WorkspaceState>>(
    () => ({
      addBrowserContext: (browserContext) => setState((state) => ({ ...state, browserContext })),
      clearBrowserContext: () => setState((state) => ({ ...state, browserContext: undefined })),
      closeRoot: (root) =>
        setState((state) => {
          if (!state.roots[root]) return state
          const roots = { ...state.roots }
          delete roots[root]
          return { ...state, roots }
        }),
      closeTab: (root, path) =>
        setState((state) => {
          const current = state.roots[root]
          if (!current) return state

          const index = current.tabs.findIndex((tab) => tab.path === path)
          if (index === -1) return state

          const tabs = current.tabs.filter((tab) => tab.path !== path)
          const selected =
            current.selected === path
              ? (tabs[Math.min(index, tabs.length - 1)]?.path ?? null)
              : current.selected

          return {
            ...state,
            roots: { ...state.roots, [root]: { ...current, selected, tabs } },
          }
        }),
      deleteEntry: (root, path) =>
        setState((state) => {
          const current = state.roots[root]
          if (!current) return state

          const prefix = `${path}/`
          const tabs = current.tabs.filter(
            (tab) => tab.path !== path && !tab.path.startsWith(prefix)
          )
          if (tabs.length === current.tabs.length) return state

          const selected =
            current.selected === path || current.selected?.startsWith(prefix)
              ? (tabs[0]?.path ?? null)
              : current.selected

          return {
            ...state,
            roots: {
              ...state.roots,
              [root]: {
                selected,
                tabs,
              },
            },
          }
        }),
      moveEntry: (root, path, target) =>
        setState((state) => {
          const current = state.roots[root]
          if (!current) return state

          const prefix = `${path}/`
          const moves = (value: string | null) => value === path || !!value?.startsWith(prefix)
          if (!moves(current.selected) && !current.tabs.some((tab) => moves(tab.path))) return state
          const relocate = (value: string) =>
            value === path ? target : `${target}/${value.slice(prefix.length)}`

          return {
            ...state,
            roots: {
              ...state.roots,
              [root]: {
                selected:
                  current.selected && moves(current.selected)
                    ? relocate(current.selected)
                    : current.selected,
                tabs: current.tabs.map((tab) => {
                  if (tab.path === path)
                    return { name: target.slice(target.lastIndexOf("/") + 1), path: target }
                  return moves(tab.path) ? { ...tab, path: relocate(tab.path) } : tab
                }),
              },
            },
          }
        }),
      openTab: (root, tab) =>
        setState((state) => {
          const current = state.roots[root] ?? emptyRoot
          const open = current.tabs.some((item) => item.path === tab.path)
          if (open && current.selected === tab.path) return state

          const tabs = open ? current.tabs : [...current.tabs, tab]
          return {
            ...state,
            roots: {
              ...state.roots,
              [root]: { ...current, selected: tab.path, tabs },
            },
          }
        }),
      previewFile: (agent, tab) =>
        setState((state) => ({
          ...state,
          pendingPreview: { agent, tab },
        })),
      resolvePreview: (agent) =>
        setState((state) =>
          state.pendingPreview?.agent === agent ? { ...state, pendingPreview: undefined } : state
        ),
      setSelected: (root, selected) =>
        setState((state) => {
          const current = state.roots[root] ?? emptyRoot
          if (current.selected === selected) return state

          return {
            ...state,
            roots: {
              ...state.roots,
              [root]: { ...current, selected },
            },
          }
        }),
    }),
    []
  )
  const value = React.useMemo(() => ({ ...state, ...actions }), [actions, state])

  return React.createElement(FileWorkspaceContext, { value }, children)
}

export function useFileWorkspace(): FileWorkspace {
  const state = React.use(FileWorkspaceContext)
  if (!state) throw new Error("useFileWorkspace must be used within FileWorkspaceProvider")
  return state
}
