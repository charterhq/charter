// The Telegram bot of the Charter Cloud waitlist: Telegram sends every update to /api/telegram.
// The answer goes back in the response to the update, so the function needs no token of the bot,
// only the secret given to Telegram with the webhook.
import { bot } from '../../src/content/bot'

interface Statement {
  bind(...values: unknown[]): Statement
  run(): Promise<{ meta: { changes: number } }>
}
interface Env {
  DB?: { prepare(sql: string): Statement }
  TELEGRAM_WEBHOOK_SECRET?: string
}
interface Chat {
  id: number
  type: string
}
interface Update {
  message?: { chat: Chat; text?: string }
  my_chat_member?: { chat: Chat; new_chat_member: { status: string } }
}

export async function onRequestPost({ request, env }: { request: Request; env: Env }): Promise<Response> {
  if (!env.DB || !env.TELEGRAM_WEBHOOK_SECRET) return new Response(null, { status: 503 })
  if (request.headers.get('X-Telegram-Bot-Api-Secret-Token') !== env.TELEGRAM_WEBHOOK_SECRET) return new Response(null, { status: 403 })
  const { message, my_chat_member: member } = (await request.json()) as Update
  const done = new Response(null, { status: 200 })
  const leave = (id: number) => env.DB!.prepare('DELETE FROM telegram WHERE chat_id = ?').bind(id).run()

  // the person blocked the bot
  if (member?.chat.type === 'private' && member.new_chat_member.status === 'kicked') await leave(member.chat.id)
  if (message?.chat.type !== 'private') return done

  const id = message.chat.id
  const say = (text: string, more: object = { link_preview_options: { is_disabled: true } }) =>
    Response.json({ method: 'sendMessage', chat_id: id, text, ...more })
  const reply_markup = { inline_keyboard: bot.links }
  const text = message.text?.trim() ?? ''
  const [command, from] = text.split(/\s+/)
  if (command === '/start') {
    await env.DB.prepare('INSERT INTO telegram (chat_id, place, created_at) VALUES (?, ?, ?) ON CONFLICT DO NOTHING')
      .bind(id, from === 'hero' || from === 'end' ? from : 'bot', Date.now())
      .run()
    // the picture of the site stands over the text
    return say(bot.joined, { reply_markup, link_preview_options: { url: bot.site, prefer_large_media: true, show_above_text: true } })
  }
  if (command === '/stop') {
    await leave(id)
    return say(bot.left)
  }
  if (!text || text.startsWith('/')) return say(bot.help, { reply_markup })
  const { meta } = await env.DB.prepare('UPDATE telegram SET answer = ? WHERE chat_id = ?').bind(text.slice(0, 500), id).run()
  return meta.changes ? say(bot.thanks) : say(bot.help, { reply_markup })
}
