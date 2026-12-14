import type { Source } from '@/api/client'

// SENDS mirrors sources.CanSend on the server: the only kinds of source that may write anything, and what they
// send. Every other source is read-only.
export const SENDS: Partial<Record<Source['kind'], string>> = {
  whatsapp: 'a sticker, a sound sticker, a voice note, your list of saved sounds or a reaction',
}

export const canSend = (kind: Source['kind']) => kind in SENDS

// sends tells whether a saved source answers the owner's # commands on this server.
export const sends = (source: Source, available: boolean | undefined) => Boolean(available && canSend(source.kind) && source.commands)
