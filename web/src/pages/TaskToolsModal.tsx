import { useState } from 'react'
import { App, Button, Input, Modal, Popconfirm, Radio, Space, Switch, Table, Typography } from 'antd'
import { deleteJSON, getJSON, postJSON } from '../api/client'
import type { OutputEntry, OutputManifest } from '../api/types'
import { formatTimestamp } from '../format'

type Tool = 'replace' | 'overwrite' | 'covers' | 'clear'

interface ReplaceResult {
  scanned: number
  changed: number
}

interface CoverResult {
  scanned: number
  planned: number
  created: number
  skipped: number
  changes: { strm: string; cover: string }[]
}

interface ClearResult {
	readonly managed_strm?: number
	readonly managed_assets?: number
  readonly scanned: number
  readonly planned: number
  readonly removed: number
  readonly kept: number
}

interface TaskToolsModalProps {
  taskId: string
  open: boolean
  onClose: () => void
  onChanged: () => void
}

export default function TaskToolsModal({ taskId, open, onClose, onChanged }: TaskToolsModalProps) {
  const { message } = App.useApp()
  const [tool, setTool] = useState<Tool>('replace')
  const [loading, setLoading] = useState(false)

  const [from, setFrom] = useState('')
  const [to, setTo] = useState('')
  const [replacePreview, setReplacePreview] = useState<ReplaceResult | null>(null)

  const [overwritePath, setOverwritePath] = useState('')

  const [coverPath, setCoverPath] = useState('/')
  const [coverPosition, setCoverPosition] = useState('10s')
  const [coverOverwrite, setCoverOverwrite] = useState(false)
  const [coverPreview, setCoverPreview] = useState<CoverResult | null>(null)
  const [clearPreview, setClearPreview] = useState<ClearResult | null>(null)
  const [manifest, setManifest] = useState<OutputManifest | null>(null)

  const switchTool = (next: Tool) => {
    setTool(next)
    setReplacePreview(null)
    setCoverPreview(null)
    setClearPreview(null)
    setManifest(null)
  }

  const run = async (action: () => Promise<void>) => {
    if (loading) return
    setLoading(true)
    try {
      await action()
    } catch (err) {
      message.error((err as Error).message)
    } finally {
      setLoading(false)
    }
  }

  const previewReplace = () =>
    run(async () => {
      setReplacePreview(
        await postJSON<ReplaceResult>(`/api/tasks/${taskId}/replace-content`, { from, to, preview: true }),
      )
    })

  const executeReplace = () =>
    run(async () => {
      const result = await postJSON<ReplaceResult>(`/api/tasks/${taskId}/replace-content`, {
        from,
        to,
        preview: false,
      })
      message.success(`已修改 ${result.changed} 个 STRM`)
      setReplacePreview(null)
      onChanged()
    })

  const fullOverwrite = () =>
    run(async () => {
      await postJSON(`/api/tasks/${taskId}/full-overwrite`, { path: overwritePath })
      message.success('全量覆写已加入队列')
      onChanged()
    })

  const previewCovers = () =>
    run(async () => {
      setCoverPreview(
        await postJSON<CoverResult>(`/api/tasks/${taskId}/covers`, {
          path: coverPath,
          position: coverPosition,
          overwrite: coverOverwrite,
          preview: true,
        }),
      )
    })

  const executeCovers = () =>
    run(async () => {
      const result = await postJSON<CoverResult>(`/api/tasks/${taskId}/covers`, {
        path: coverPath,
        position: coverPosition,
        overwrite: coverOverwrite,
        preview: false,
      })
      message.success(`已生成 ${result.created} 张封面`)
      setCoverPreview(null)
      onChanged()
    })

  const clearGenerated = () =>
    run(async () => {
      const result = await deleteJSON<ClearResult>(`/api/tasks/${taskId}/generated`)
      message.success(`已清除 ${result.removed} 个受管文件`)
      setClearPreview(null)
      setManifest(null)
      onChanged()
    })

  const previewClear = () =>
    run(async () => {
      setClearPreview(await getJSON<ClearResult>(`/api/tasks/${taskId}/generated`))
    })

  return (
    <Modal title="任务工具" open={open} onCancel={onClose} footer={null} width={560}>
      <Space direction="vertical" size="middle" style={{ width: '100%' }}>
        <Radio.Group value={tool} onChange={(e) => switchTool(e.target.value as Tool)}>
          <Radio.Button value="replace">内容替换</Radio.Button>
          <Radio.Button value="overwrite">全量覆写</Radio.Button>
          <Radio.Button value="covers">提取封面</Radio.Button>
          <Radio.Button value="clear">清除生成文件</Radio.Button>
        </Radio.Group>

        {tool === 'replace' && (
          <Space direction="vertical" style={{ width: '100%' }}>
            <Input
              aria-label="查找内容"
              placeholder="查找内容"
              value={from}
              onChange={(e) => {
                setFrom(e.target.value)
                setReplacePreview(null)
              }}
            />
            <Input
              aria-label="替换内容"
              placeholder="替换为"
              value={to}
              onChange={(e) => {
                setTo(e.target.value)
                setReplacePreview(null)
              }}
            />
            {replacePreview && (
              <Typography.Text>
                扫描 {replacePreview.scanned} 个 STRM，将修改 {replacePreview.changed} 个
              </Typography.Text>
            )}
            <Space>
              <Button loading={loading} disabled={!from} onClick={() => void previewReplace()}>
                预览
              </Button>
              {replacePreview && (
                <Button type="primary" danger loading={loading} onClick={() => void executeReplace()}>
                  确认执行
                </Button>
              )}
            </Space>
          </Space>
        )}

        {tool === 'overwrite' && (
          <Space direction="vertical" style={{ width: '100%' }}>
            <Input
              aria-label="全量覆写路径"
              placeholder="可选源路径，留空覆写整个任务"
              value={overwritePath}
              onChange={(e) => setOverwritePath(e.target.value)}
            />
            <Popconfirm
              title="全量覆写"
              description="将重新生成该任务的全部生成文件（忽略增量），确认执行？"
              okText="覆写"
              cancelText="取消"
              okButtonProps={{ danger: true }}
              onConfirm={() => void fullOverwrite()}
            >
              <Button danger loading={loading}>
                执行覆写
              </Button>
            </Popconfirm>
          </Space>
        )}

        {tool === 'covers' && (
          <Space direction="vertical" style={{ width: '100%' }}>
            <Input
              aria-label="封面提取路径"
              placeholder="任务内子目录（/ 表示全部）"
              value={coverPath}
              onChange={(e) => {
                setCoverPath(e.target.value)
                setCoverPreview(null)
              }}
            />
            <Input
              aria-label="截帧时间"
              placeholder="截帧时间（例如 10s、1m30s）"
              value={coverPosition}
              onChange={(e) => {
                setCoverPosition(e.target.value)
                setCoverPreview(null)
              }}
            />
            <Space>
              <Switch
                aria-label="覆盖已有同名 JPG"
                checked={coverOverwrite}
                onChange={(checked) => {
                  setCoverOverwrite(checked)
                  setCoverPreview(null)
                }}
              />
              <Typography.Text>覆盖已有同名 JPG</Typography.Text>
            </Space>
            {coverPreview && (
              <Typography.Text>
                扫描 {coverPreview.scanned} 个 STRM，计划生成 {coverPreview.planned} 张封面，跳过{' '}
                {coverPreview.skipped} 张
              </Typography.Text>
            )}
            <Space>
              <Button loading={loading} onClick={() => void previewCovers()}>
                预览
              </Button>
              {coverPreview && (
                <Button type="primary" loading={loading} onClick={() => void executeCovers()}>
                  确认执行
                </Button>
              )}
            </Space>
          </Space>
        )}

        {tool === 'clear' && (
          <Space direction="vertical" style={{ width: '100%' }}>
            <Typography.Text type="secondary">
              仅删除输出清单中属于该任务且内容未变的 STRM 和复制的附属文件。旧任务通过签名校验衔接 STRM；无法确认归属或已被修改的用户文件会保留。
            </Typography.Text>
            {clearPreview && (
              <Typography.Text>
                扫描 {clearPreview.scanned} 个候选文件，可清除 {clearPreview.planned} 个，保留{' '}
                {clearPreview.kept} 个
                {'；'}受管 STRM {clearPreview.managed_strm ?? clearPreview.planned} 个，受管附属文件 {clearPreview.managed_assets ?? 0} 个
              </Typography.Text>
            )}
            <Space>
              <Button
                type={clearPreview ? 'default' : 'primary'}
                loading={loading}
                onClick={() => void previewClear()}
              >
                检查可清理文件
              </Button>
              <Button loading={loading} onClick={() => void run(async () => {
                setManifest(await getJSON<OutputManifest>(`/api/tasks/${encodeURIComponent(taskId)}/manifest`))
              })}>
                查看输出清单
              </Button>
              {clearPreview && clearPreview.planned > 0 && (
                <Popconfirm
                  title="确认清除"
                  description={`将删除 ${clearPreview.planned} 个已验证的受管文件，并保留 ${clearPreview.kept} 个文件。`}
                  okText="删除"
                  cancelText="取消"
                  okButtonProps={{ danger: true }}
                  onConfirm={() => void clearGenerated()}
                >
                  <Button danger loading={loading}>
                    确认清除
                  </Button>
                </Popconfirm>
              )}
            </Space>
            {manifest && (
              <>
                <Typography.Text type="secondary">
                  {manifest.exists ? `输出清单记录 ${Object.keys(manifest.entries).length} 个文件；实际可清除数量以重新检查为准。` : '尚未建立输出清单；首次运行会衔接已验证的旧 STRM。'}
                </Typography.Text>
                <Table<OutputEntry>
                  size="small"
                  rowKey="relative_path"
                  dataSource={Object.values(manifest.entries).sort((a, b) => a.relative_path.localeCompare(b.relative_path))}
                  pagination={{ pageSize: 10, showSizeChanger: false }}
                  scroll={{ x: 660 }}
                  columns={[
                    { title: '输出相对路径', dataIndex: 'relative_path' },
                    { title: '类型', dataIndex: 'kind', render: (kind: string) => kind === 'strm' ? 'STRM' : '附属文件' },
                    { title: '源存储', dataIndex: 'storage_id' },
                    { title: '源路径', dataIndex: 'source_path' },
                    { title: '更新时间', dataIndex: 'updated_at', render: formatTimestamp },
                  ]}
                />
              </>
            )}
          </Space>
        )}
      </Space>
    </Modal>
  )
}
