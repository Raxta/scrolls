import type { MessageKey } from '../i18n'
import { createRouter, createWebHistory, type RouteRecordRaw } from 'vue-router'
import DashboardView from '../views/DashboardView.vue'
import TicketsView from '../views/TicketsView.vue'
import EpicsView from '../views/EpicsView.vue'
import EpicDetailView from '../views/EpicDetailView.vue'
import AdrListView from '../views/AdrListView.vue'
import DocsView from '../views/DocsView.vue'
import EntityDetailView from '../views/EntityDetailView.vue'
import { selectProject } from '../composables/useProjects'
import { parseEntityUid } from '../utils/entity'

export interface AppRouteMeta {
  title: MessageKey
  section: 'dashboard' | 'tickets' | 'epics' | 'adrs' | 'docs' | 'collections' | 'audit' | 'entity'
}

const routes: RouteRecordRaw[] = [
  {
    path: '/',
    name: 'dashboard',
    component: DashboardView,
    meta: { title: 'nav.dashboard', section: 'dashboard' } satisfies AppRouteMeta,
  },
  {
    path: '/tickets',
    name: 'tickets',
    component: TicketsView,
    meta: { title: 'nav.tickets', section: 'tickets' } satisfies AppRouteMeta,
  },
  {
    path: '/epics',
    name: 'epics',
    component: EpicsView,
    meta: { title: 'nav.epics', section: 'epics' } satisfies AppRouteMeta,
  },
  {
    path: '/epics/:epicId',
    name: 'epic-detail',
    component: EpicDetailView,
    props: true,
    meta: { title: 'type.epic', section: 'epics' } satisfies AppRouteMeta,
  },
  {
    path: '/adrs',
    name: 'adrs',
    component: AdrListView,
    meta: { title: 'nav.adrs', section: 'adrs' } satisfies AppRouteMeta,
  },
  {
    path: '/docs',
    name: 'docs',
    component: DocsView,
    meta: { title: 'nav.docs', section: 'docs' } satisfies AppRouteMeta,
  },
  {
    path: '/projects/:project/views/:viewId?',
    name: 'collection',
    component: () => import('../views/CollectionView.vue'),
    props: true,
    meta: { title: 'nav.collections', section: 'collections' } satisfies AppRouteMeta,
  },
  {
    path: '/audit',
    name: 'audit',
    component: () => import('../views/AuditHealthView.vue'),
    meta: { title: 'nav.audit', section: 'audit' } satisfies AppRouteMeta,
  },
  {
    path: '/entities/:uid(.*)',
    name: 'entity-detail',
    component: EntityDetailView,
    props: true,
    meta: { title: 'nav.entity', section: 'entity' } satisfies AppRouteMeta,
  },
  {
    path: '/:pathMatch(.*)*',
    redirect: { name: 'dashboard' },
  },
]

const router = createRouter({
  history: createWebHistory(),
  routes,
  scrollBehavior(to, _from, saved) {
    if (to.hash || to.query.line || history.state?.source) return false
    return saved ?? { top: 0 }
  },
})

router.beforeEach((to) => {
  if (to.name !== 'entity-detail') return
  const { project, type, localId } = parseEntityUid(String(to.params.uid))
  if (type === 'epic' && project && localId) {
    return {
      name: 'epic-detail',
      params: { epicId: localId },
      query: { ...to.query, project },
      hash: to.hash,
    }
  }
})

router.afterEach((to, _from, failure) => {
  if (failure) return
  let project = history.state?.project
  if (to.name === 'collection') project = to.params.project
  if (to.name === 'entity-detail') project = parseEntityUid(String(to.params.uid)).project || to.query.project
  if (to.name === 'tickets' || to.name === 'epic-detail' || to.name === 'adrs' || to.name === 'docs' ||
    (to.name === 'audit' && to.query.tab === 'links')) {
    project = to.query.project || project
  }
  if (typeof project === 'string' && project) selectProject(project)
})

export default router
