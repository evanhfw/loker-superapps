// Semua data DUMMY dan fiktif.
export const STAGES = ['preparing', 'applied', 'online test', 'interview', 'final interview', 'offer'] as const
export type Stage = (typeof STAGES)[number]

export type Application = {
  id: number
  company: string
  role: string
  stage: Stage
  status: 'active'
  nextAction?: string
  notes: string
  events: { at: string; kind: string; note: string }[]
  docs: { kind: string; path: string; version: number }[]
}

export const applications: Application[] = [
  {
    id: 1,
    company: 'Contoh Bank A',
    role: 'Credit Risk Analyst',
    stage: 'final interview',
    status: 'active',
    nextAction: 'Final interview on-site',
    notes: '',
    events: [
      { at: '—', kind: 'applied', note: '' },
      { at: '—', kind: 'tes', note: '' },
      { at: '—', kind: 'interview', note: '' },
    ],
    docs: [
      { kind: 'CV', path: '~/resume/resume-contoh-bank-a-credit-risk-analyst.md', version: 2 },
      { kind: 'Cover letter', path: '~/resume/coverletter-contoh-bank-a-credit-risk-analyst.md', version: 1 },
    ],
  },
  {
    id: 2,
    company: 'Contoh Consulting B',
    role: 'Forensic Associate',
    stage: 'online test',
    status: 'active',
    nextAction: 'Online test',
    notes: '',
    events: [{ at: '—', kind: 'applied', note: '' }],
    docs: [{ kind: 'CV', path: '~/resume/resume-contoh-consulting-b-forensic-associate.md', version: 1 }],
  },
  {
    id: 3,
    company: 'Contoh Tambang C',
    role: 'Management Trainee',
    stage: 'preparing',
    status: 'active',
    notes: '',
    events: [],
    docs: [],
  },
]

export type WatchItem = {
  id: number
  company: string
  role: string
  deadline: string | null
  how: string
  whyFit: string
  status: 'pending' | 'done' | 'skipped'
}

// Fiktif: contoh tampilan saja.
export const watchlist: WatchItem[] = [
  { id: 1, company: 'Contoh Bank A', role: 'Credit Risk Analyst', deadline: '2026-12-05', how: 'Daftar via portal karier', whyFit: '(contoh) cocok dengan fokus risk', status: 'pending' },
  { id: 2, company: 'Contoh Consulting B', role: 'Forensic Associate', deadline: '2026-12-12', how: 'Kirim CV via email HR', whyFit: '', status: 'pending' },
  { id: 3, company: 'Contoh Tambang C', role: 'Management Trainee', deadline: null, how: '', whyFit: '', status: 'pending' },
  { id: 4, company: 'Contoh Fintech D', role: 'Fraud Analyst', deadline: '2026-11-28', how: 'LinkedIn', whyFit: '', status: 'skipped' },
]

export type Msg = {
  role: 'user' | 'agent'
  text: string
  tools?: string[]
  status?: 'ok' | 'partial' | 'error'
  cost?: number
}

export const seedMessages: Msg[] = [
  { role: 'user', text: 'sebut satu lowongan di watchlist' },
  { role: 'agent', text: 'Contoh Bank A, Credit Risk Analyst. Deadline 5 Des. Daftar lewat portal karier.', tools: ['baca watchlist.json'], status: 'ok', cost: 0.004 },
]

export const fakeReply = {
  tools: ['membaca applications.json', 'membuka ~/resume/resume.md', 'menyusun ringkasan'],
  text: 'Ini jawaban palsu dari prototipe. Di versi nyata teks ini datang lewat SSE dari Hermes, token per token. Saya tidak melamar apa pun; saya hanya menyiapkan draft untuk kamu periksa.',
}
