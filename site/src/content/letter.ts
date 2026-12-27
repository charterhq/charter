// The letter that confirms an address on the waiting list of Charter Cloud (functions/api/waitlist.ts).
// It is plain on purpose: with a big button Gmail files it under Promotions.
export function letter(origin: string, token: string) {
  const confirm = `${origin}/#waitlist=${token}`
  const leave = `${origin}/#leave=${token}`
  const ask = 'Please confirm your email address for Charter Cloud:'
  const then = 'After that we will write to you when Charter Cloud opens.'
  const why = 'Someone entered this address on charterhq.io. If it was not you, ignore this letter or'
  return {
    subject: 'Confirm your email address',
    text: `Hello,\n\n${ask}\n${confirm}\n\n${then}\n\n${why} remove the address: ${leave}\n\nCharter\n`,
    html: `<p>Hello,</p>
<p>${ask}<br><a href="${confirm}">${confirm}</a></p>
<p>${then}</p>
<p>${why} <a href="${leave}">remove the address</a>.</p>
<p>Charter</p>`,
  }
}
