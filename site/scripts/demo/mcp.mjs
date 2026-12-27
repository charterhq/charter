// A tool server of the demo: it lists the functions of the systems on the map and does nothing.
import { createServer } from 'node:http'

const tools = ['tickets-get_ticket', 'tickets-search', 'tickets-reply', 'kb-search', 'crm-get_customer', 'chat-send'].map((name) => ({
  name,
  description: name,
  inputSchema: { type: 'object', properties: {} },
}))
createServer(async (req, res) => {
  let body = ''
  for await (const part of req) body += part
  const { id, method, params } = body ? JSON.parse(body) : {}
  if (id === undefined) return res.writeHead(req.method === 'POST' ? 202 : 405).end()
  const result =
    method === 'initialize'
      ? { protocolVersion: params.protocolVersion, capabilities: { tools: {} }, serverInfo: { name: 'demo', version: '1' } }
      : method === 'tools/list'
        ? { tools }
        : {}
  res.writeHead(200, { 'Content-Type': 'application/json' }).end(JSON.stringify({ jsonrpc: '2.0', id, result }))
}).listen(8095)
