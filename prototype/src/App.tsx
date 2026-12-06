import { useEffect, useRef, useState, useSyncExternalStore, type Dispatch, type SetStateAction } from 'react'
import { Drawer } from '@base-ui/react/drawer'
import { Toaster, toast } from 'sonner'
import { AnimatePresence, motion } from 'motion/react'
import NumberFlow from '@number-flow/react'
import { applications, fakeReply, seedMessages, STAGES, watchlist as seedWatch, type Application, type Msg, type WatchItem } from './data'

type Tab = 'papan' | 'watchlist' | 'chat' | 'inbox'
const TODAY = new Date('2026-12-03')
const ease = [0.23, 1, 0.32, 1] as const

function daysLeft(d: string | null) {
  if (!d) return null
  return Math.round((new Date(d).getTime() - TODAY.getTime()) / 86400000)
}

const WIDE = '(min-width: 1024px)'
function useWide() {
  return useSyncExternalStore(
    (cb) => { const m = matchMedia(WIDE); m.addEventListener('change', cb); return () => m.removeEventListener('change', cb) },
    () => matchMedia(WIDE).matches,
  )
}

function Stats({ watch }: { watch: WatchItem[] }) {
  const soon = watch.filter((w) => w.status === 'pending' && (daysLeft(w.deadline) ?? Infinity) <= 7).length
  const late = applications.filter((a) => STAGES.indexOf(a.stage) >= STAGES.indexOf('interview')).length
  return (
    <div className="stats">
      <div className="stat"><b>{applications.length}</b><span>lamaran aktif</span></div>
      <div className="stat"><b className={soon ? 'warn' : ''}>{soon}</b><span>deadline ≤ 7 hari</span></div>
      <div className="stat"><b>{late}</b><span>tahap interview+</span></div>
    </div>
  )
}

function Progress({ stage }: { stage: Application['stage'] }) {
  const i = STAGES.indexOf(stage)
  return (
    <div className="progress" aria-label={`tahap ${i + 1} dari ${STAGES.length}`}>
      {STAGES.map((s, j) => <span key={s} className={j <= i ? 'on' : ''} />)}
    </div>
  )
}

function Board({ onOpen, watch }: { onOpen: (a: Application) => void; watch: WatchItem[] }) {
  return (
    <>
      <header className="head">
        <h1>Papan lamaran</h1>
      </header>
      <Stats watch={watch} />
      <div className="board">
      {STAGES.map((s) => {
        const items = applications.filter((a) => a.stage === s)
        return (
          <section key={s} className={items.length ? '' : 'faded'}>
            <h2>{s} <span className="count">{items.length}</span></h2>
            {items.map((a) => (
              <button key={a.id} className="card tap" onClick={() => onOpen(a)}>
                <div className="row">
                  <div className="avatar">{a.company[0]}</div>
                  <div className="grow">
                    <b>{a.company}</b>
                    <span className="muted">{a.role}</span>
                  </div>
                </div>
                <Progress stage={a.stage} />
                {a.nextAction && <small className="next">Berikutnya · {a.nextAction}</small>}
              </button>
            ))}
          </section>
        )
      })}
      </div>
    </>
  )
}

function Detail({ a, onClose, wide }: { a: Application | null; onClose: () => void; wide: boolean }) {
  return (
    <Drawer.Root swipeDirection={wide ? 'right' : 'down'} open={!!a} onOpenChange={(o) => !o && onClose()}>
      <Drawer.Portal>
        <Drawer.Backdrop className="backdrop" />
        <Drawer.Viewport className="viewport">
          <Drawer.Popup className="sheet">
            <div className="handle" />
            {a && (
              <Drawer.Content>
                <div className="row">
                  <div className="avatar lg">{a.company[0]}</div>
                  <div className="grow">
                    <Drawer.Title className="title">{a.company}</Drawer.Title>
                    <Drawer.Description className="muted">{a.role}</Drawer.Description>
                  </div>
                  <span className="pill">{a.stage}</span>
                </div>
                <Progress stage={a.stage} />

                <h2>Catatan</h2>
                <p className={a.notes ? '' : 'empty'}>{a.notes || 'Belum ada catatan.'}</p>

                <h2>Timeline</h2>
                {a.events.length === 0 && <p className="empty">Belum ada event.</p>}
                <ol className="timeline">
                  {a.events.map((e, i) => (
                    <li key={i}><b>{e.kind}</b> <small className="muted">{e.at}</small> {e.note}</li>
                  ))}
                </ol>

                <h2>Dokumen</h2>
                {a.docs.length === 0 && <p className="empty">Belum ada dokumen.</p>}
                {a.docs.map((d) => (
                  <div key={d.path} className="card row">
                    <div className="grow">
                      <b>{d.kind} <span className="pill sm">v{d.version}</span></b>
                      <small className="mono muted">{d.path}</small>
                    </div>
                    <button className="btn" onClick={() => toast('Prototipe', { description: 'Di versi nyata ini membuka file (read-only).' })}>Buka</button>
                  </div>
                ))}
                <p className="guard">App tidak pernah menekan Apply. Kamu yang kirim.</p>
              </Drawer.Content>
            )}
          </Drawer.Popup>
        </Drawer.Viewport>
      </Drawer.Portal>
    </Drawer.Root>
  )
}

function Watchlist({ items, setItems }: { items: WatchItem[]; setItems: Dispatch<SetStateAction<WatchItem[]>> }) {
  const pending = items.filter((w) => w.status === 'pending')
  const rest = items.filter((w) => w.status !== 'pending')

  function mark(w: WatchItem, status: WatchItem['status']) {
    setItems((xs) => xs.map((x) => (x.id === w.id ? { ...x, status } : x)))
    toast(`${w.company} → ${status}`, {
      action: { label: 'Urungkan', onClick: () => setItems((xs) => xs.map((x) => (x.id === w.id ? { ...x, status: 'pending' } : x))) },
    })
  }

  return (
    <>
      <header className="head">
        <h1>Watchlist</h1>
        <p className="sub">{pending.length} menunggu</p>
      </header>
      <div className="grid">
      <AnimatePresence initial={false}>
        {pending.map((w) => {
          const d = daysLeft(w.deadline)
          return (
            <motion.div
              key={w.id}
              layout
              exit={{ opacity: 0, scale: 0.96 }}
              transition={{ duration: 0.2, ease }}
              className="card"
            >
              <div className="row">
                <div className="grow">
                  <b>{w.company}</b>
                  <span className="muted">{w.role}</span>
                </div>
                {d !== null && <span className={`pill ${d <= 3 ? 'warn' : ''}`}>{d} hari</span>}
              </div>
              <small className="muted">{w.deadline ? `Deadline ${w.deadline}` : 'Deadline: —'} · {w.how || 'cara daftar: —'}</small>
              <div className="actions">
                <button className="btn primary" onClick={() => toast.success('Prototipe: lamaran baru dibuat (dummy).')}>Buat lamaran</button>
                <button className="btn" onClick={() => mark(w, 'done')}>Selesai</button>
                <button className="btn ghost" onClick={() => mark(w, 'skipped')}>Skip</button>
              </div>
            </motion.div>
          )
        })}
      </AnimatePresence>
      </div>
      <details className="fold">
        <summary>Selesai / dilewati ({rest.length})</summary>
        {rest.map((w) => (
          <div key={w.id} className="card row dim">
            <div className="grow"><b>{w.company}</b><span className="muted">{w.role}</span></div>
            <span className="pill">{w.status}</span>
          </div>
        ))}
      </details>
    </>
  )
}

function Chat() {
  const [msgs, setMsgs] = useState<Msg[]>(seedMessages)
  const [input, setInput] = useState('')
  const [live, setLive] = useState<{ tools: string[]; text: string } | null>(null)
  const [failNext, setFailNext] = useState(false)
  const timer = useRef<number | undefined>(undefined)
  const endRef = useRef<HTMLDivElement>(null)
  const total = msgs.reduce((s, m) => s + (m.cost ?? 0), 0)

  useEffect(() => endRef.current?.scrollIntoView({ block: 'end' }), [msgs, live])
  useEffect(() => () => window.clearInterval(timer.current), [])

  function run(fail: boolean) {
    let i = 0
    let tool = 0
    setLive({ tools: [], text: '' })
    timer.current = window.setInterval(() => {
      i++
      if (i % 8 === 0 && tool < fakeReply.tools.length) tool++
      const text = fakeReply.text.slice(0, i * 3)
      if (fail && i > 14) {
        window.clearInterval(timer.current)
        setLive(null)
        setMsgs((m) => [...m, { role: 'agent', text: 'Provider error 504.', status: 'error' }])
        return
      }
      setLive({ tools: fakeReply.tools.slice(0, tool), text })
      if (text.length >= fakeReply.text.length) {
        window.clearInterval(timer.current)
        setLive(null)
        setMsgs((m) => [...m, { role: 'agent', text: fakeReply.text, tools: fakeReply.tools, status: 'ok', cost: 0.012 }])
      }
    }, 60)
  }

  function send() {
    if (!input.trim() || live) return
    setMsgs((m) => [...m, { role: 'user', text: input }])
    setInput('')
    run(failNext)
  }

  function stop() {
    window.clearInterval(timer.current)
    setMsgs((m) => [...m, { role: 'agent', text: live?.text ?? '', status: 'partial', cost: 0.006 }])
    setLive(null)
  }

  function retry() {
    setMsgs((m) => m.slice(0, -1))
    run(false)
  }

  return (
    <div className="chat">
      <header className="head">
        <h1>Agent loker</h1>
        <div className="sub usage">
          Hari ini <NumberFlow value={total} format={{ style: 'currency', currency: 'USD', minimumFractionDigits: 3 }} />
          <label className="switch"><input type="checkbox" checked={failNext} onChange={(e) => setFailNext(e.target.checked)} /> simulasikan gagal</label>
        </div>
      </header>
      <div className="msgs">
        {msgs.map((m, i) => (
          <motion.div
            key={i}
            initial={{ opacity: 0, y: 8 }}
            animate={{ opacity: 1, y: 0 }}
            transition={{ duration: 0.2, ease }}
            className={`msg ${m.role}`}
          >
            {m.tools && <div className="tools">{m.tools.map((t) => <span key={t} className="tool">{t}</span>)}</div>}
            <p>{m.text}</p>
            {m.status === 'partial' && <small className="warn">Berhenti sebelum selesai.</small>}
            {m.status === 'error' && (
              <div className="row">
                <small className="err">Gagal.</small>
                {i === msgs.length - 1 && <button className="btn sm" onClick={retry}>Coba lagi</button>}
              </div>
            )}
          </motion.div>
        ))}
        {live && (
          <div className="msg agent">
            {live.tools.length > 0 && <div className="tools">{live.tools.map((t, j) => <span key={t} className={`tool ${j === live.tools.length - 1 ? 'busy' : ''}`}>{t}</span>)}</div>}
            <p>{live.text || <span className="dots"><i /><i /><i /></span>}</p>
          </div>
        )}
        <div ref={endRef} />
      </div>
      <form className="composer" onSubmit={(e) => { e.preventDefault(); send() }}>
        <input value={input} onChange={(e) => setInput(e.target.value)} placeholder="Tanya agent…" />
        {live ? <button type="button" className="btn" onClick={stop}>Stop</button> : <button className="btn primary" disabled={!input.trim()}>Kirim</button>}
      </form>
    </div>
  )
}

function Inbox() {
  const [items, setItems] = useState([{ id: 0, t: 'Tanya HR Contoh Consulting B soal format online test' }])
  const [v, setV] = useState('')
  return (
    <>
      <header className="head">
        <h1>Tangkap cepat</h1>
        <p className="sub">Di versi nyata: ditulis ke Obsidian Inbox/.</p>
      </header>
      <form className="composer" onSubmit={(e) => { e.preventDefault(); if (v.trim()) { setItems([{ id: Date.now(), t: v }, ...items]); setV(''); toast.success('Tersimpan') } }}>
        <input value={v} onChange={(e) => setV(e.target.value)} placeholder="Catat sesuatu…" />
        <button className="btn primary" disabled={!v.trim()}>Simpan</button>
      </form>
      <AnimatePresence initial={false}>
        {items.map((x) => (
          <motion.div key={x.id} layout initial={{ opacity: 0, y: -8 }} animate={{ opacity: 1, y: 0 }} transition={{ duration: 0.2, ease }} className="card">
            {x.t}
          </motion.div>
        ))}
      </AnimatePresence>
    </>
  )
}

const TABS: [Tab, string][] = [['papan', 'Papan'], ['watchlist', 'Watchlist'], ['chat', 'Chat'], ['inbox', 'Inbox']]

export default function App() {
  const [tab, setTab] = useState<Tab>('papan')
  const [open, setOpen] = useState<Application | null>(null)
  const [watch, setWatch] = useState<WatchItem[]>(seedWatch)
  const wide = useWide()
  // Desktop: chat selalu tampil di panel kanan, jadi bukan tab.
  const view = wide && tab === 'chat' ? 'papan' : tab
  return (
    <div className="app">
      <div className="banner">PROTOTIPE · data dummy · tanpa backend</div>
      <div className="shell">
      <nav>
        {TABS.filter(([k]) => !(wide && k === 'chat')).map(([k, l]) => (
          <button key={k} className={view === k ? 'on' : ''} onClick={() => setTab(k)}>
            {view === k && <motion.span layoutId="tab" className="tab-bg" transition={{ type: 'spring', duration: 0.35, bounce: 0.15 }} />}
            <span className="tab-label">{l}</span>
          </button>
        ))}
      </nav>
      <main>
        {view === 'papan' && <Board onOpen={setOpen} watch={watch} />}
        {view === 'watchlist' && <Watchlist items={watch} setItems={setWatch} />}
        {view === 'chat' && <Chat />}
        {view === 'inbox' && <Inbox />}
      </main>
      {wide && <aside className="side"><Chat /></aside>}
      </div>
      <Detail a={open} onClose={() => setOpen(null)} wide={wide} />
      <Toaster position="top-center" richColors closeButton />
    </div>
  )
}
