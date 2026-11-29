import { useState } from 'react'
import { Alert, App, Button, Card, Checkbox, Input, InputNumber, Select, Space, Typography } from 'antd'
import type { FNOSConfig, FNOSRefreshConfig } from '../../api/types'
import SecretInput from '../../components/SecretInput'
import { postJSON } from '../../api/client'

export const defaultFNOS: FNOSConfig = {
 enabled: false, endpoint: '', force_https: false, insecure_skip_verify: false,
 username: '', password: '', token: '', api_key: '', signing_secret: '', timeout_seconds: 30,
 refresh: { enabled: false },
}

function Field({ label, id, children }: { label: string; id: string; children: React.ReactNode }) {
 return <div style={{ marginBottom: 12 }}><label htmlFor={id}>{label}</label><div>{children}</div></div>
}

export function FNOSRefreshFields({ value = { enabled: false }, onChange = () => {}, prefix = 'fnos-refresh' }: {
 value?: FNOSRefreshConfig; onChange?: (value: FNOSRefreshConfig) => void; prefix?: string;
}) {
 const patch = (next: Partial<FNOSRefreshConfig>) => onChange({ ...value, ...next })
 const mappings = value.path_mappings ?? []
 return <Space direction="vertical" style={{ width: '100%' }}>
  <Checkbox checked={value.enabled} onChange={e => patch({ enabled: e.target.checked })}>任务完成后自动刷新飞牛影视</Checkbox>
  <Field label="匹配路径来源" id={`${prefix}-source`}>
   <Select id={`${prefix}-source`} value={value.path_source || 'source'} style={{ width: '100%' }}
    options={[{ value: 'source', label: '任务源目录（飞牛挂载的网盘）' }, { value: 'destination', label: 'STRM 输出目录（需飞牛版本支持）' }]}
    onChange={path_source => patch({ path_source })} />
  </Field>
  <Field label="指定媒体库 ID（留空自动匹配）" id={`${prefix}-library`}>
   <Input id={`${prefix}-library`} value={value.library_id ?? ''} onChange={e => patch({ library_id: e.target.value })} />
  </Field>
  <Typography.Text>路径映射：任务中的路径 → 飞牛可见路径。按最长目录前缀匹配；不填时使用原路径。</Typography.Text>
  {mappings.map((mapping, index) => <Space key={index} align="start" wrap>
   <Input aria-label={`任务路径 ${index + 1}`} placeholder="/电影" value={mapping.from} onChange={e => patch({ path_mappings: mappings.map((m, i) => i === index ? { ...m, from: e.target.value } : m) })} />
   <span>→</span>
   <Input aria-label={`飞牛路径 ${index + 1}`} placeholder="/vol1/media/电影" value={mapping.to} onChange={e => patch({ path_mappings: mappings.map((m, i) => i === index ? { ...m, to: e.target.value } : m) })} />
   <Button aria-label={`删除飞牛映射 ${index + 1}`} onClick={() => patch({ path_mappings: mappings.filter((_, i) => i !== index) })}>删除</Button>
  </Space>)}
  <Button onClick={() => patch({ path_mappings: [...mappings, { from: '', to: '' }] })}>添加飞牛路径映射</Button>
  <Space wrap>
   <Checkbox checked={value.scan_task_root !== false} onChange={e => patch({ scan_task_root: e.target.checked })}>扫描任务根目录</Checkbox>
   <Checkbox checked={value.scan_changed_dirs !== false} onChange={e => patch({ scan_changed_dirs: e.target.checked })}>扫描本次遍历的子目录</Checkbox>
   <Checkbox checked={value.remove_missing ?? false} onChange={e => patch({ remove_missing: e.target.checked })}>移除缺失影片</Checkbox>
  </Space>
  {value.remove_missing && <Alert type="warning" showIcon message="缺失影片清理的公开协议尚待核对；当前只提交扫描并记录清理未执行告警。" />}
  <Field label="额外扫描目录（每行一个，须在所选任务根目录内）" id={`${prefix}-dirs`}>
   <Input.TextArea id={`${prefix}-dirs`} rows={3} value={(value.directories ?? []).join('\n')}
    onChange={e => patch({ directories: e.target.value.split('\n') })} onBlur={() => patch({ directories: (value.directories ?? []).map(s => s.trim()).filter(Boolean) })} />
  </Field>
 </Space>
}

export default function FNOSPanel({ value = defaultFNOS, onChange }: { value?: FNOSConfig; onChange: (value: FNOSConfig) => void }) {
 const { message } = App.useApp()
 const [testing, setTesting] = useState(false)
 const [result, setResult] = useState<{ ok: boolean; text: string } | null>(null)
 const patch = (next: Partial<FNOSConfig>) => { setResult(null); onChange({ ...value, ...next }) }
 const test = async () => {
  setTesting(true)
  try {
   const response = await postJSON<{ libraries: number }>('/api/fnos/test', { config: value })
   setResult({ ok: true, text: `连接成功，可访问 ${response.libraries} 个媒体库` })
  } catch (error) {
   const text = error instanceof Error ? error.message : '飞牛连接失败'
   setResult({ ok: false, text }); void message.error(text)
  } finally { setTesting(false) }
 }
 return <Card size="small" title="飞牛影视刷新">
  <Typography.Paragraph type="secondary">刷新挂载媒体库；是否支持 STRM 取决于飞牛版本。服务默认关闭，刷新失败会保留已经生成的文件。真实 fnOS 实例兼容性仍待验证。</Typography.Paragraph>
  <Space direction="vertical" style={{ width: '100%' }}>
   <Checkbox checked={value.enabled} onChange={e => patch({ enabled: e.target.checked })}>启用飞牛服务</Checkbox>
   <Field label="飞牛服务地址" id="fnos-endpoint"><Input id="fnos-endpoint" placeholder="https://nas.example:5667（不包含 /v）" value={value.endpoint} onChange={e => patch({ endpoint: e.target.value })} /></Field>
   <Checkbox checked={value.force_https} onChange={e => patch({ force_https: e.target.checked })}>强制 HTTPS（保留端口）</Checkbox>
   <Checkbox checked={value.insecure_skip_verify} onChange={e => patch({ insecure_skip_verify: e.target.checked })}>允许自签证书（跳过 TLS 证书验证）</Checkbox>
   {value.insecure_skip_verify && <Alert showIcon type="warning" message="证书验证已关闭，可能遭到中间人攻击；仅用于可信网络中的自签证书服务。默认保持关闭。" />}
   <Typography.Text type="secondary">凭据已脱敏；留空保存保留原值。Token 过期自动续签需要账号和密码。签名密钥与 API Key 需成对填写。</Typography.Text>
   {([
    ['username', '飞牛账号'], ['password', '飞牛密码'], ['token', '飞牛 API Token'], ['api_key', '飞牛签名 API Key'], ['signing_secret', '飞牛签名密钥'],
   ] as const).map(([key, label]) => <Field key={key} label={label} id={`fnos-${key}`}><SecretInput id={`fnos-${key}`} value={value[key]} placeholder="留空保留原值" onChange={text => patch({ [key]: text })} /></Field>)}
   <Field label="刷新总超时（秒，0 使用 30 秒）" id="fnos-timeout"><InputNumber id="fnos-timeout" min={0} max={300} precision={0} value={value.timeout_seconds} onChange={n => patch({ timeout_seconds: n ?? 0 })} /></Field>
   <Button loading={testing} disabled={!value.endpoint} onClick={() => void test()}>测试飞牛连接</Button>
   {result && <Alert type={result.ok ? 'success' : 'error'} message={result.text} />}
   <Typography.Text strong>所有任务的默认刷新设置（可在任务表单中覆盖）</Typography.Text>
   <FNOSRefreshFields value={value.refresh} onChange={refresh => patch({ refresh })} />
  </Space>
 </Card>
}
