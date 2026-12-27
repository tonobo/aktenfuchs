import { useNavigate } from '@tanstack/react-router'
import { FileDownIcon } from 'lucide-react'
import { useEffect, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { stashIncoming } from '@/lib/upload'
import { toastError } from '@/ui'

const hasFiles = (e: DragEvent) => e.dataTransfer?.types.includes('Files') ?? false

/** Files can be dropped on any page; the upload page then asks for the rest. */
export function DropZone() {
  const { t } = useTranslation('shell')
  const navigate = useNavigate()
  const [over, setOver] = useState(false)
  useEffect(() => {
    // Every element fires its own enter and leave, so count them.
    let depth = 0
    const enter = (e: DragEvent) => {
      if (!hasFiles(e)) return
      depth++
      setOver(true)
    }
    const leave = (e: DragEvent) => {
      if (hasFiles(e) && --depth <= 0) setOver(false)
    }
    const move = (e: DragEvent) => {
      if (hasFiles(e)) e.preventDefault()
    }
    const drop = (e: DragEvent) => {
      depth = 0
      setOver(false)
      // A page may have its own target and mark the event as handled.
      if (!hasFiles(e) || e.defaultPrevented) return
      e.preventDefault()
      const files = [...(e.dataTransfer?.files ?? [])]
      if (files.length) void stashIncoming(files).then((incoming) => navigate({ to: '/upload', search: { incoming } }), toastError)
    }
    window.addEventListener('dragenter', enter)
    window.addEventListener('dragleave', leave)
    window.addEventListener('dragover', move)
    window.addEventListener('drop', drop)
    return () => {
      window.removeEventListener('dragenter', enter)
      window.removeEventListener('dragleave', leave)
      window.removeEventListener('dragover', move)
      window.removeEventListener('drop', drop)
    }
  }, [navigate])
  if (!over) return null
  return (
    <div className="pointer-events-none fixed inset-0 z-[80] grid animate-fade place-items-center bg-canvas/92 p-6">
      <div className="grid size-full max-w-3xl place-items-center rounded-lg border-3 border-dashed border-fox p-8 text-center">
        <div>
          <FileDownIcon aria-hidden className="mx-auto mb-4 size-12 text-fox-text" strokeWidth={1.75} />
          <p className="text-2xl font-bold">{t('drop.title')}</p>
          <p className="mt-2 text-ink-2">{t('drop.text')}</p>
        </div>
      </div>
    </div>
  )
}
