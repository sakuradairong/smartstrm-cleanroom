import { useState } from 'react'
import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { App as AntApp } from 'antd'
import FNOSPanel, { defaultFNOS, FNOSRefreshFields } from './FNOSFields'
import type { FNOSConfig, FNOSRefreshConfig } from '../../api/types'

function renderPanel(config: FNOSConfig = defaultFNOS) {
 function Wrapper() {
  const [value, setValue] = useState(config)
  return <AntApp><FNOSPanel value={value} onChange={setValue} /></AntApp>
 }
 return render(<Wrapper />)
}
afterEach(() => vi.unstubAllGlobals())

test('旧配置默认关闭并保持 TLS 校验，只有显式勾选自签才出现风险提示', async () => {
 const user = userEvent.setup()
 renderPanel()
 expect(screen.getByLabelText('启用飞牛服务')).not.toBeChecked()
 expect(screen.getByLabelText('允许自签证书（跳过 TLS 证书验证）')).not.toBeChecked()
 expect(screen.getByLabelText('扫描任务根目录')).toBeChecked()
 expect(screen.getByLabelText('移除缺失影片')).not.toBeChecked()
 expect(screen.queryByText(/证书验证已关闭/)).not.toBeInTheDocument()
 await user.click(screen.getByLabelText('允许自签证书（跳过 TLS 证书验证）'))
 expect(screen.getByText(/证书验证已关闭/)).toBeInTheDocument()
 await user.click(screen.getByLabelText('强制 HTTPS（保留端口）'))
 expect(screen.getByLabelText('强制 HTTPS（保留端口）')).toBeChecked()
})

test('测试连接提交当前草稿和脱敏凭据，失败保留设置且不提交保存', async () => {
 const user = userEvent.setup()
 const fetch = vi.fn().mockResolvedValue({ ok: false, status: 502, text: async () => JSON.stringify({ error: 'fnos HTTP status 500' }) })
 vi.stubGlobal('fetch', fetch)
 renderPanel({ ...defaultFNOS, endpoint: 'https://nas.test', username: '********', password: '********', token: '********' })
 for (const label of ['飞牛账号', '飞牛密码', '飞牛 API Token']) {
  expect(screen.getByLabelText(label)).toHaveAttribute('type', 'password')
  expect(screen.getByLabelText(label)).toHaveValue('********')
 }
 fireEvent.change(screen.getByLabelText('飞牛密码'), { target: { value: '' } })
 await user.click(screen.getByRole('button', { name: '测试飞牛连接' }))
 await waitFor(() => expect(fetch).toHaveBeenCalledOnce())
 expect(fetch.mock.calls[0][0]).toBe('/api/fnos/test')
 expect(JSON.parse(fetch.mock.calls[0][1].body).config).toMatchObject({ password: '', username: '********', endpoint: 'https://nas.test', insecure_skip_verify: false })
 expect(await screen.findAllByText('fnos HTTP status 500')).not.toHaveLength(0)
 expect(screen.getByLabelText('飞牛服务地址')).toHaveValue('https://nas.test')
 fetch.mockResolvedValue({ ok: true, status: 200, text: async () => JSON.stringify({ libraries: 3 }) })
 await user.click(screen.getByRole('button', { name: '测试飞牛连接' }))
 expect(await screen.findByText('连接成功，可访问 3 个媒体库')).toBeInTheDocument()
})

test('路径映射、扫描开关和指定目录可编辑并完整输出', async () => {
 const user = userEvent.setup()
 let value: FNOSRefreshConfig = { enabled: false }
 function Wrapper() {
  const [options, setOptions] = useState(value)
  return <FNOSRefreshFields value={options} onChange={next => { value = next; setOptions(next) }} />
 }
 render(<Wrapper />)
 await user.click(screen.getByRole('button', { name: '添加飞牛路径映射' }))
 fireEvent.change(screen.getByLabelText('任务路径 1'), { target: { value: '/cloud' } })
 fireEvent.change(screen.getByLabelText('飞牛路径 1'), { target: { value: '/nas' } })
 await user.click(screen.getByLabelText('任务完成后自动刷新飞牛影视'))
 await user.click(screen.getByLabelText('扫描任务根目录'))
 fireEvent.change(screen.getByLabelText(/额外扫描目录/), { target: { value: '/cloud/movies\n/cloud/tv\n' } })
 fireEvent.blur(screen.getByLabelText(/额外扫描目录/))
 expect(value).toMatchObject({ enabled: true, scan_task_root: false, path_mappings: [{ from: '/cloud', to: '/nas' }], directories: ['/cloud/movies', '/cloud/tv'] })
})
