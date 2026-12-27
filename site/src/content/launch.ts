// The message to everyone on the waitlist on the day Charter Cloud opens (scripts/waitlist-send.mjs).
// It is a draft: while `link` is empty, the script sends only the test. The site promised these people
// 10% off the subscription for the first 3 months: say here how to get it before the link goes in.
export const launch = {
  name: 'launch', // one mailing; nobody gets the same one twice
  link: '',
  subject: 'Charter Cloud is open',
  text: 'Charter Cloud is open. You asked us to tell you, so here it is:',
  after: 'We run the servers, you run the agents. If something does not work, tell us on Discord: https://charterhq.io/discord',
  leave: 'You get this letter because you joined the waitlist on charterhq.io.',
  button: 'Open Charter Cloud',
}
