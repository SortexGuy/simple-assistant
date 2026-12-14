import { screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, describe, expect, it, vi } from 'vitest'
import type { Provider, Source } from '@/api/client'
import { mockApi, renderAt, stamp } from '@/test/render'
import SourcesPage from './SourcesPage'

afterEach(() => vi.unstubAllGlobals())

const whatsapp: Source = {
  id: 2,
  name: 'Phone',
  kind: 'whatsapp',
  enabled: true,
  provider_id: 1,
  sync_minutes: null,
  instructions: '',
  commands: true,
  filter_mode: 'all',
  selected_chats: 0,
  status: 'connected',
  account: '',
  last_error: '',
  ...stamp,
}
const gmail: Source = { ...whatsapp, id: 1, name: 'Mail', kind: 'gmail', commands: false }
const claude: Provider = { id: 1, name: 'Claude', kind: 'claude_code', base_url: 'http://claude:8080', model: 'haiku', has_api_key: false, areas: [], ...stamp }

async function setUp(kind: RegExp) {
  await userEvent.click((await screen.findAllByRole('button', { name: 'Add source' }))[0])
  const dialog = await screen.findByRole('dialog', { name: 'New source' })
  await userEvent.click(within(dialog).getByRole('radio', { name: kind }))
  await userEvent.click(within(dialog).getByRole('button', { name: 'Continue' }))
  await userEvent.type(within(dialog).getByLabelText('Name'), 'Phone')
  return dialog
}

describe('Sources that can also send', () => {
  it('tells the owner a WhatsApp source answers their # commands and lets them opt out at setup', async () => {
    const calls = mockApi({
      'GET /api/sources': { sources: [], default_sync_minutes: 10, commands_available: true },
      'GET /api/providers': { providers: [claude] },
      'POST /api/sources': { ...whatsapp, commands: false },
    })
    renderAt('/sources', '/sources', <SourcesPage />)
    const dialog = await setUp(/WhatsApp/)
    expect(within(dialog).getByText(/also sends/)).toBeInTheDocument()
    const answer = within(dialog).getByRole('switch', { name: 'Answer my # commands' })
    expect(answer).toHaveAttribute('aria-checked', 'true')
    await userEvent.click(answer)
    expect(answer).toHaveAttribute('aria-checked', 'false')
    await userEvent.click(within(dialog).getByRole('button', { name: 'Save source' }))
    await vi.waitFor(() =>
      expect(calls).toContainEqual(expect.objectContaining({ method: 'POST', path: '/api/sources', body: expect.objectContaining({ commands: false }) })),
    )
  })

  it('leaves commands on when the owner keeps them', async () => {
    const calls = mockApi({
      'GET /api/sources': { sources: [], default_sync_minutes: 10, commands_available: true },
      'GET /api/providers': { providers: [claude] },
      'POST /api/sources': whatsapp,
    })
    renderAt('/sources', '/sources', <SourcesPage />)
    const dialog = await setUp(/WhatsApp/)
    await userEvent.click(within(dialog).getByRole('button', { name: 'Save source' }))
    await vi.waitFor(() => expect(calls.some((c) => c.method === 'POST')).toBe(true))
    expect(calls.find((c) => c.method === 'POST')?.body).not.toHaveProperty('commands')
  })

  it('keeps the read-only promise for sources that never send', async () => {
    mockApi({ 'GET /api/sources': { sources: [], default_sync_minutes: 10, commands_available: true }, 'GET /api/providers': { providers: [claude] } })
    renderAt('/sources', '/sources', <SourcesPage />)
    const dialog = await setUp(/Gmail/)
    expect(within(dialog).getByText(/It never sends, deletes or marks messages/)).toBeInTheDocument()
    expect(within(dialog).queryByRole('switch', { name: 'Answer my # commands' })).not.toBeInTheDocument()
  })

  it('keeps WhatsApp read-only when the commands are not set up on the server', async () => {
    mockApi({ 'GET /api/sources': { sources: [], default_sync_minutes: 10, commands_available: false }, 'GET /api/providers': { providers: [claude] } })
    renderAt('/sources', '/sources', <SourcesPage />)
    const dialog = await setUp(/WhatsApp/)
    expect(within(dialog).getByText(/It never sends, deletes or marks messages/)).toBeInTheDocument()
    expect(within(dialog).queryByRole('switch', { name: 'Answer my # commands' })).not.toBeInTheDocument()
  })

  it('shows which sources send and lets the owner opt out later', async () => {
    const calls = mockApi({
      'GET /api/sources': { sources: [whatsapp, gmail], default_sync_minutes: 10, commands_available: true },
      'GET /api/providers': { providers: [claude] },
      'PATCH /api/sources/2': { ...whatsapp, commands: false },
    })
    renderAt('/sources', '/sources', <SourcesPage />)
    expect(within(await screen.findByRole('listitem', { name: 'Phone' })).getByText(/answers your # commands/)).toBeInTheDocument()
    expect(within(screen.getByRole('listitem', { name: 'Mail' })).queryByText(/# commands/)).not.toBeInTheDocument()

    await userEvent.click(screen.getByRole('button', { name: 'Edit Phone' }))
    const dialog = await screen.findByRole('dialog', { name: 'Edit Phone' })
    await userEvent.click(within(dialog).getByRole('switch', { name: 'Answer my # commands' }))
    await userEvent.click(within(dialog).getByRole('button', { name: 'Save' }))
    await vi.waitFor(() => expect(calls).toContainEqual(expect.objectContaining({ method: 'PATCH', path: '/api/sources/2', body: { commands: false } })))

    await userEvent.click(screen.getByRole('button', { name: 'Edit Mail' }))
    expect(within(await screen.findByRole('dialog', { name: 'Edit Mail' })).queryByRole('switch')).not.toBeInTheDocument()
  })
})
