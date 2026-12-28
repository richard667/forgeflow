import http from 'node:http'

/**
 * Deterministic Mock OpenAI-compatible SSE LLM Server for Playwright E2E tests.
 * Streams real incremental SSE events including:
 * - reasoning_content (thinking trace)
 * - tool_calls (tool call name + arguments)
 * - Markdown content chunks (headings, list, table, code block)
 */
export function startMockLLMServer(port = 18089) {
  const server = http.createServer((req, res) => {
    if (req.method === 'GET' && req.url === '/health') {
      res.writeHead(200, { 'Content-Type': 'application/json' })
      res.end(JSON.stringify({ ok: true }))
      return
    }

    if (req.method === 'POST' && req.url?.endsWith('/chat/completions')) {
      let body = ''
      req.on('data', (chunk) => {
        body += chunk.toString()
      })
      req.on('end', async () => {
        let parsed = {}
        try {
          parsed = JSON.parse(body || '{}')
        } catch {
          // ignore
        }
        const messages = Array.isArray(parsed.messages) ? parsed.messages : []
        const lastUser = [...messages].reverse().find((m) => m.role === 'user')?.content || ''
        const wantStream = Boolean(parsed.stream)

        const specReply = [
          '# 需求 Spec：用户通知中心',
          '',
          '## 1. 目标',
          `基于用户输入「${String(lastUser).slice(0, 60)}」，构建站内消息与邮件通知模块。`,
          '',
          '## 2. 核心行为',
          '- **B1**：支持按类型查询未读通知列表。',
          '- **B2**：支持单条与全部标记已读。',
          '',
          '| 接口 | 方法 | 说明 |',
          '| --- | --- | --- |',
          '| `/api/v1/notifications` | GET | 分页获取通知 |',
          '| `/api/v1/notifications/read` | POST | 标记已读 |',
          '',
          '```json',
          '{"status": "ok", "unread": 3}',
          '```',
        ].join('\n')

        if (!wantStream) {
          res.writeHead(200, { 'Content-Type': 'application/json' })
          res.end(
            JSON.stringify({
              id: 'chatcmpl-e2e-nonstream',
              object: 'chat.completion',
              choices: [
                {
                  index: 0,
                  message: {
                    role: 'assistant',
                    reasoning_content: '先拆解需求边界，再列出核心 API 契约。',
                    content: specReply,
                  },
                  finish_reason: 'stop',
                },
              ],
            }),
          )
          return
        }

        res.writeHead(200, {
          'Content-Type': 'text/event-stream',
          'Cache-Control': 'no-cache',
          Connection: 'keep-alive',
        })

        const sendChunk = (delta, finishReason = null) => {
          const payload = {
            id: 'chatcmpl-e2e-stream',
            object: 'chat.completion.chunk',
            choices: [{ index: 0, delta, finish_reason: finishReason }],
          }
          res.write(`data: ${JSON.stringify(payload)}\n\n`)
        }

        const sleep = (ms) => new Promise((r) => setTimeout(r, ms))

        // 1. Stream reasoning/thinking chunks
        for (const t of ['步骤 1：分析用户需求与边界条件。\n', '步骤 2：查询现有接口规范并生成标准 Spec。']) {
          sendChunk({ reasoning_content: t })
          await sleep(35)
        }

        // 2. Stream a tool call chunk
        sendChunk({
          tool_calls: [
            {
              index: 0,
              id: 'call_e2e_spec_check',
              type: 'function',
              function: { name: 'check_spec_template', arguments: '{"module":' },
            },
          ],
        })
        await sleep(35)
        sendChunk({
          tool_calls: [
            {
              index: 0,
              function: { arguments: '"notifications","version":"v1"}' },
            },
          ],
        })
        await sleep(35)

        // 3. Stream Markdown content in multiple chunks
        const lines = specReply.split('\n')
        for (let i = 0; i < lines.length; i++) {
          const piece = lines[i] + (i < lines.length - 1 ? '\n' : '')
          sendChunk({ content: piece })
          await sleep(25)
        }

        sendChunk({}, 'stop')
        res.write('data: [DONE]\n\n')
        res.end()
      })
      return
    }

    res.writeHead(404, { 'Content-Type': 'application/json' })
    res.end(JSON.stringify({ error: 'not found' }))
  })

  return new Promise((resolve, reject) => {
    server.on('error', reject)
    server.listen(port, '127.0.0.1', () => resolve(server))
  })
}
