// The letter that confirms an address on the waiting list of Charter Cloud (functions/api/waitlist.ts).
export function letter(origin: string, token: string) {
  const confirm = `${origin}/#waitlist=${token}`
  const leave = `${origin}/#leave=${token}`
  const why = 'You get this letter because someone entered your address on charterhq.io. If it was not you, ignore it.'
  return {
    subject: 'Confirm your place on the Charter Cloud waitlist',
    text: `Open this link to join the Charter Cloud waitlist:\n${confirm}\n\nWe will write to you when Charter Cloud opens.\n\n${why}\nRemove my address: ${leave}\n`,
    html: `<div style="max-width:480px;margin:0 auto;padding:32px 16px;font:16px/1.55 'IBM Plex Sans',Helvetica,Arial,sans-serif;color:#0f1d2b">
<p style="margin:0 0 24px">Press the button to join the Charter Cloud waitlist. We will write to you when Charter Cloud opens.</p>
<p style="margin:0 0 32px"><a href="${confirm}" style="display:inline-block;padding:10px 18px;border-radius:4px;background:#0f1d2b;color:#ffffff;text-decoration:none">Join the waitlist</a></p>
<p style="margin:0;font-size:13px;color:#5b6b7c">${why} <a href="${leave}" style="color:#5b6b7c">Remove my address</a></p>
</div>`,
  }
}
