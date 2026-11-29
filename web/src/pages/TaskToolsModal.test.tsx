import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { App as AntApp } from 'antd'
import TaskToolsModal from './TaskToolsModal'

type FetchResult = { status?: number; body?: unknown }
type FetchHandler = (url: string, init?: RequestInit) => FetchResult | Promise<FetchResult>

function stubFetch(handler: FetchHandler) {
  const mock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = typeof input === 'string' ? input : input.toString()
    const result = await handler(url, init)
    const status = result.status ?? 200
    return {
      ok: status >= 200 && status < 300,
      status,
      text: async () => (result.body === undefined ? '' : JSON.stringify(result.body)),
    } as Response
  })
  vi.stubGlobal('fetch', mock)
  return mock
}

function renderModal() {
  const onChanged = vi.fn()
  render(
    <AntApp>
      <TaskToolsModal taskId="t1" open onClose={() => {}} onChanged={onChanged} />
    </AntApp>,
  )
  return { onChanged }
}

function bodyOf(mock: ReturnType<typeof stubFetch>, call: number) {
  return JSON.parse(mock.mock.calls[call][1]?.body as string)
}

afterEach(() => {
  vi.unstubAllGlobals()
})

test('内容替换两段式：先预览后执行', async () => {
  const fetchMock = stubFetch((url, init) => {
    if (url === '/api/tasks/t1/replace-content' && init?.method === 'POST') {
      return { body: { scanned: 5, changed: 2 } }
    }
    throw new Error('unexpected fetch: ' + url)
  })
  const user = userEvent.setup()
  const { onChanged } = renderModal()
  const dialog = await screen.findByRole('dialog')
  // 默认工具即“内容替换”
  await user.click(within(dialog).getByPlaceholderText('查找内容'))
  await user.paste('http://old')
  await user.click(within(dialog).getByPlaceholderText('替换为'))
  await user.paste('http://new')
  await user.click(within(dialog).getByRole('button', { name: /预\s*览/ }))
  expect(await within(dialog).findByText(/扫描 5 个 STRM，将修改 2 个/)).toBeInTheDocument()
  expect(fetchMock).toHaveBeenCalledTimes(1)
  expect(bodyOf(fetchMock, 0)).toEqual({ from: 'http://old', to: 'http://new', preview: true })
  await user.click(within(dialog).getByRole('button', { name: '确认执行' }))
  expect(await screen.findByText('已修改 2 个 STRM')).toBeInTheDocument()
  expect(fetchMock).toHaveBeenCalledTimes(2)
  expect(bodyOf(fetchMock, 1)).toEqual({ from: 'http://old', to: 'http://new', preview: false })
  expect(onChanged).toHaveBeenCalled()
}, 15000)

test('全量覆写需要危险确认后才发出 POST', async () => {
  const fetchMock = stubFetch((url, init) => {
    if (url === '/api/tasks/t1/full-overwrite' && init?.method === 'POST') {
      return { status: 202, body: { status: 'queued' } }
    }
    throw new Error('unexpected fetch: ' + url)
  })
  const user = userEvent.setup()
  renderModal()
  const dialog = await screen.findByRole('dialog')
  await user.click(within(dialog).getByText('全量覆写'))
  await user.click(within(dialog).getByRole('button', { name: '执行覆写' }))
  // 出现确认框，确认前不得发出请求
  const overwritePrompt = await screen.findByText(/将重新生成该任务的全部生成文件/)
  expect(fetchMock).not.toHaveBeenCalled()
  await user.click(within(overwritePrompt.closest('.ant-popover') as HTMLElement).getByRole('button', { name: /覆\s*写/ }))
  await waitFor(() => {
    expect(fetchMock).toHaveBeenCalledWith(
      '/api/tasks/t1/full-overwrite',
      expect.objectContaining({ method: 'POST', body: JSON.stringify({ path: '' }) }),
    )
  })
  expect(await screen.findByText('全量覆写已加入队列')).toBeInTheDocument()
})

test('清除生成文件先预览计数再确认调用 DELETE', async () => {
  const fetchMock = stubFetch((url, init) => {
    if (url === '/api/tasks/t1/generated' && (!init?.method || init.method === 'GET')) {
      return { body: { scanned: 3, planned: 2, removed: 0, kept: 1, managed_strm: 1, managed_assets: 1 } }
    }
    if (url === '/api/tasks/t1/generated' && init?.method === 'DELETE') {
      return { body: { scanned: 3, planned: 2, removed: 2, kept: 1, managed_strm: 1, managed_assets: 1 } }
    }
    throw new Error('unexpected fetch: ' + url)
  })
  const user = userEvent.setup()
  const { onChanged } = renderModal()
  const dialog = await screen.findByRole('dialog')
  await user.click(within(dialog).getByText('清除生成文件'))
  await user.click(within(dialog).getByRole('button', { name: '检查可清理文件' }))
  expect(await within(dialog).findByText('扫描 3 个候选文件，可清除 2 个，保留 1 个；受管 STRM 1 个，受管附属文件 1 个')).toBeInTheDocument()
  expect(fetchMock).toHaveBeenCalledTimes(1)
  expect(fetchMock.mock.calls[0][0]).toBe('/api/tasks/t1/generated')
  expect(fetchMock.mock.calls[0][1]).toBeUndefined()
  expect(fetchMock).not.toHaveBeenCalledWith(
    '/api/tasks/t1/generated',
    expect.objectContaining({ method: 'DELETE' }),
  )
  await user.click(within(dialog).getByRole('button', { name: '确认清除' }))
  await screen.findByText(/将删除 2 个已验证的受管文件，并保留 1 个文件/)
  await user.click(screen.getByRole('button', { name: /删\s*除/ }))
  await waitFor(() => {
    expect(fetchMock).toHaveBeenCalledWith(
      '/api/tasks/t1/generated',
      expect.objectContaining({ method: 'DELETE' }),
    )
  })
  expect(await screen.findByText('已清除 2 个受管文件')).toBeInTheDocument()
  expect(onChanged).toHaveBeenCalled()
})

test('工具箱可只读查看任务输出清单的源路径与附属类型', async () => {
  const fetchMock = stubFetch((url) => {
    if (url === '/api/tasks/t1/manifest') return { body: {
      task_id: 't1', destination: '/strm/films', exists: true,
      entries: { 'Film.mkv.nfo': { relative_path: 'Film.mkv.nfo', kind: 'asset', storage_id: 'local', source_path: '/films/Film.nfo', updated_at: '2026-11-29T10:00:00Z' } },
    } }
    throw new Error('unexpected fetch: ' + url)
  })
  const user = userEvent.setup()
  renderModal()
  const dialog = await screen.findByRole('dialog')
  await user.click(within(dialog).getByText('清除生成文件'))
  await user.click(within(dialog).getByRole('button', { name: '查看输出清单' }))
  expect(await screen.findByText('/films/Film.nfo')).toBeInTheDocument()
  expect(screen.getByText('Film.mkv.nfo')).toBeInTheDocument()
  expect(screen.getByText('附属文件')).toBeInTheDocument()
  expect(screen.getByText(/输出清单记录 1 个文件/)).toBeInTheDocument()
  expect(fetchMock).toHaveBeenCalledTimes(1)
  expect(fetchMock.mock.calls[0][1]).toBeUndefined()
  expect(within(dialog).queryByRole('button', { name: '确认清除' })).not.toBeInTheDocument()
})

test('封面提取按后端 CoverOptions 字段两段式提交', async () => {
  const fetchMock = stubFetch((url, init) => {
    if (url === '/api/tasks/t1/covers' && init?.method === 'POST') {
      const body = JSON.parse(init?.body as string)
      if (body.preview === true) {
        return { body: { scanned: 5, planned: 3, created: 0, skipped: 1, changes: [] } }
      }
      return { body: { scanned: 5, planned: 3, created: 3, skipped: 1, changes: [] } }
    }
    throw new Error('unexpected fetch: ' + url)
  })
  const user = userEvent.setup()
  const { onChanged } = renderModal()
  const dialog = await screen.findByRole('dialog')
  await user.click(within(dialog).getByText('提取封面'))
  const pathInput = within(dialog).getByPlaceholderText('任务内子目录（/ 表示全部）')
  await user.clear(pathInput)
  await user.click(pathInput)
  await user.paste('/sub')
  await user.click(within(dialog).getByRole('switch'))
  await user.click(within(dialog).getByRole('button', { name: /预\s*览/ }))
  expect(
    await within(dialog).findByText(/扫描 5 个 STRM，计划生成 3 张封面，跳过 1 张/),
  ).toBeInTheDocument()
  expect(fetchMock).toHaveBeenCalledTimes(1)
  expect(bodyOf(fetchMock, 0)).toEqual({ path: '/sub', position: '10s', overwrite: true, preview: true })
  await user.click(within(dialog).getByRole('button', { name: '确认执行' }))
  expect(await screen.findByText('已生成 3 张封面')).toBeInTheDocument()
  expect(fetchMock).toHaveBeenCalledTimes(2)
  expect(bodyOf(fetchMock, 1)).toEqual({ path: '/sub', position: '10s', overwrite: true, preview: false })
  expect(onChanged).toHaveBeenCalled()
})
