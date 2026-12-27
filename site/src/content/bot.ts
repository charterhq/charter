// The words of the Telegram bot of the waitlist (functions/api/telegram.ts).
export const bot = {
  joined:
    '⛵ You are on the Charter Cloud waitlist. I will write to you here when it opens, and you get 10% off your first 3 months.\n\nWhat would you hand to an agent first? Answer in one message if you like, we read them all.\n\n/stop takes you off the list.',
  thanks: 'Thank you, we read every answer.',
  left: 'You are off the list. /start puts you back.',
  help: '/start puts you on the Charter Cloud waitlist, /stop takes you off it.',
  site: 'https://charterhq.io/',
  // under the first message and under the help, a row for each line
  links: [
    [{ text: 'Website', url: 'https://charterhq.io/' }, { text: 'Docs', url: 'https://docs.charterhq.io/' }],
    [{ text: 'Learn', url: 'https://charterhq.io/learn/' }, { text: 'GitHub', url: 'https://github.com/charterhq/charter' }],
    [{ text: 'Discord', url: 'https://charterhq.io/discord' }],
  ],
}
