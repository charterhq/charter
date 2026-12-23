// The lessons of charterhq.io/learn: the same files the section Learn of Charter reads (learn/ of the repository).
import list from '../../../learn/lessons.json'

type Words = { title: string; lead: string; cover: string; summary?: string; chapters?: { title: string; text: string }[]; links?: { label: string; href: string }[] }
type Film = { version: number; published: string; languages: string[]; seconds: number; chapters: number[] }
export type Lesson = { id: string; color: string; words: Words; film?: Film & { video: string; poster: string; picture: (i: number) => string } }

const MEDIA = import.meta.env.PUBLIC_LEARN_MEDIA ?? 'https://media.charterhq.io/learn'
const words = import.meta.glob<Words>('../../../learn/*/en.json', { eager: true, import: 'default' })

export const lessons: Lesson[] = (list as { id: string; color: string; film?: Film }[]).map((l) => {
  const at = l.film && `${MEDIA}/${l.id}/${l.film.version}/en`
  return {
    id: l.id,
    color: l.color,
    words: words[`../../../learn/${l.id}/en.json`],
    film: l.film && { ...l.film, video: `${at}.mp4`, poster: `${at}-poster.webp`, picture: (i) => `${at}-${i + 1}.webp` },
  }
})

export const clock = (s: number) => `${Math.floor(s / 60)}:${String(Math.floor(s % 60)).padStart(2, '0')}`
