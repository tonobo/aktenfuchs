import { connect } from 'node:net'
import { expect, test } from '../fixtures.ts'
import { invoice, pdf, word } from '../paper.ts'

test('a mail address is set up, and what is sent there arrives', async ({ mara: page, demo }) => {
  const name = `Kopierer ${word()}`
  const local = word().toLowerCase()
  const company = `${word()} Mietservice GmbH`
  await page.goto('/settings/channels')
  await page.getByRole('link', { name: 'Neuer Weg' }).click()
  await page.getByText('Eigene Mailadresse').click()
  await page.getByLabel('Name').fill(name)
  await page.getByLabel(/Adresse für die Scans/).fill(`${local}@post.winterfeld.example`)
  await page.getByLabel(/Erlaubte Absender/).fill('kopierer@winterfeld.example')
  await page.getByRole('button', { name: 'Einrichten' }).click()
  await expect(page.getByText(`„${name}“ ist eingerichtet`)).toBeVisible()
  // The server completes the address, so that nobody can guess it.
  const address = (await page.locator('main').getByText(new RegExp(`${local}[-a-z0-9]*@post`)).first().innerText()).match(/\S+@\S+/)![0]

  await send(demo.smtp, 'kopierer@winterfeld.example', address, pdf(invoice(company)))
  await page.goto('/inbox')
  await expect(page.locator('main').getByText(company).or(page.locator(`main input[value*="${company}"]`)).first()).toBeVisible({ timeout: 20_000 })

  await page.goto('/settings/channels')
  await page.getByRole('link', { name: new RegExp(name) }).or(page.getByText(name)).first().click()
  // The page shows it at once, the printer is refused as soon as it is saved.
  const saved = page.waitForResponse((r) => r.request().method() === 'PATCH' && r.ok())
  await page.getByRole('switch', { name: 'Eingeschaltet' }).click()
  await saved
  await expect(page.getByText('Ausgeschaltet. Es kommt nichts an')).toBeVisible()
  await expect(send(demo.smtp, 'kopierer@winterfeld.example', address, pdf(invoice(company, 'noch einmal')))).rejects.toThrow(/^5\d\d/)
})

/** The least of SMTP that a device speaks. */
async function send(server: string, from: string, to: string, file: Buffer) {
  const [host, port] = server.split(':')
  const socket = connect(Number(port), host)
  try {
    const replies = socket.setEncoding('utf8')[Symbol.asyncIterator]() as AsyncIterator<string>
    let rest = ''
    const reply = async () => {
      for (;;) {
        const end = /^\d{3} .*\r\n/m.exec(rest)
        if (end) {
          rest = rest.slice(end.index + end[0].length)
          if (!/^[23]/.test(end[0])) throw new Error(end[0].trim())
          return
        }
        const { value, done } = await replies.next()
        if (done) throw new Error('connection closed')
        rest += value
      }
    }
    const say = async (line: string) => {
      socket.write(`${line}\r\n`)
      await reply()
    }
    await reply()
    await say('EHLO kopierer.winterfeld.example')
    await say(`MAIL FROM:<${from}>`)
    await say(`RCPT TO:<${to}>`)
    await say('DATA')
    await say([`From: <${from}>`, `To: <${to}>`, 'Subject: Scan', `Message-ID: <${Date.now()}.${Math.random()}@winterfeld.example>`, `Date: ${new Date().toUTCString()}`, 'MIME-Version: 1.0',
      'Content-Type: multipart/mixed; boundary=xx', '', '--xx', 'Content-Type: application/pdf; name=scan.pdf', 'Content-Disposition: attachment; filename=scan.pdf',
      'Content-Transfer-Encoding: base64', '', file.toString('base64').replace(/.{76}/g, '$&\r\n'), '--xx--', '.'].join('\r\n'))
  } finally {
    socket.destroy()
  }
}
