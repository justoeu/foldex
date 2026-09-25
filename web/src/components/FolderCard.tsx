import { memo, useState, type ReactNode } from 'react'
import { useTranslation } from 'react-i18next'
import { Icon, I } from './icons'
import { primaryColor } from '../lib/tagColor'
import { useObjectStoreGeneration } from '../api/status'
import { fileUrlWithStoreGeneration, storedImageSrc } from '../lib/url'
import { FolderRapidView } from './FolderRapidView'
import type { Folder, PreviewTile, PreviewFolderTile } from '../api/types'

// A single tile inside the 2x2 preview grid. Either a link (with image or
// favicon) or a sub-folder (mini iPhone-style folder icon in the parent's
// color), or empty (dashed placeholder).
type Tile =
  | { kind: 'link'; data: PreviewTile }
  | { kind: 'folder'; data: PreviewFolderTile }
  | { kind: 'empty' }

type Props = Readonly<{
  folder: Folder
  onOpen: (id: number) => void
  onEdit?: (folder: Folder) => void
  // Called when a link card is dropped on this folder. App.tsx handles the
  // PATCH and query invalidation; FolderCard only signals the gesture.
  onDropLink?: (linkId: number, folderId: number) => void
  // Called when a note card is dropped on this folder — same contract as
  // onDropLink, PATCHing the note's folder_id instead.
  onDropNote?: (noteId: number, folderId: number) => void
  // Called when ANOTHER folder card is dropped on this one. Source becomes
  // child of target. App.tsx checks for cycles (target descendant of source)
  // before issuing the PATCH — FolderCard only signals the gesture.
  onDropFolder?: (sourceId: number, targetId: number) => void
  // When true, hide the 2x2 preview tile area entirely and render the card as
  // a thin one-line strip (icon + name + count). Hovering or focusing the
  // title opens the RapidView popover listing preview_folders + preview_links.
  compact?: boolean
}>

const MIME_LINK = 'application/x-foldex-link'
const MIME_NOTE = 'application/x-foldex-note'
const MIME_FOLDER = 'application/x-foldex-folder'

export function parseDropId(raw: string): number | null {
  const id = Number(raw)
  return id || null
}

function dropKind(types: ReadonlyArray<string>): 'link' | 'note' | 'folder' | null {
  if (types.includes(MIME_LINK)) return 'link'
  if (types.includes(MIME_NOTE)) return 'note'
  if (types.includes(MIME_FOLDER)) return 'folder'
  return null
}

// iPhone-style folder card: 2x2 grid of mini-thumbnails (preview_links) inside
// the preview area, folder name + link count in the body. Empty folder shows
// dashed tiles + "Pasta vazia" label.
// memo: same rationale as LinkCard — dense grids re-render hot when App state
// flips (sidebar toggle, dialog open) and props are stable.
export const FolderCard = memo(FolderCardImpl)
FolderCard.displayName = 'FolderCard'

function FolderCardImpl({ folder, onOpen, onEdit, onDropLink, onDropNote, onDropFolder, compact }: Props) {
  const { t } = useTranslation()
  const tiles = mixTiles(folder.preview_links, folder.preview_folders)
  const total = folder.link_count + folder.folder_count
  const overflow = Math.max(0, total - 4)
  const accent = primaryColor(folder.color)
  const [dragOver, setDragOver] = useState(false)
  const [dragging, setDragging] = useState(false)

  const dropHandlers: Array<{
    mime: string
    call?: (id: number) => void
    reject?: (id: number) => boolean
  }> = [
    { mime: MIME_LINK, call: onDropLink && ((id) => onDropLink(id, folder.id)) },
    { mime: MIME_NOTE, call: onDropNote && ((id) => onDropNote(id, folder.id)) },
    {
      mime: MIME_FOLDER,
      call: onDropFolder && ((id) => onDropFolder(id, folder.id)),
      reject: (id) => id === folder.id,
    },
  ]

  return (
    <div
      className={folderCardClass(!!compact, dragOver, dragging)}
      draggable
      onDragStart={(e) => {
        e.dataTransfer.setData(MIME_FOLDER, String(folder.id))
        e.dataTransfer.effectAllowed = 'move'
        setDragging(true)
      }}
      onDragEnd={() => setDragging(false)}
      onDragOver={(e) => {
        const kind = dropKind(Array.from(e.dataTransfer.types))
        if (!kind) return
        // Same-folder drop = no-op (signals the user is dragging the card
        // back to itself); don't show the highlight.
        if (kind === 'folder') {
          const raw = e.dataTransfer.getData(MIME_FOLDER)
          const id = parseDropId(raw)
          if (id === folder.id) return
        }
        e.preventDefault()
        e.dataTransfer.dropEffect = 'move'
      }}
      onDragEnter={(e) => {
        const kind = dropKind(Array.from(e.dataTransfer.types))
        if (!kind) return
        if (kind === 'folder') {
          // dataTransfer.getData is empty during dragenter on some browsers,
          // so we accept the highlight here and re-check on drop.
        }
        setDragOver(true)
      }}
      onDragLeave={(e) => {
        const next = e.relatedTarget as Node | null
        if (!next || !(e.currentTarget as Node).contains(next)) setDragOver(false)
      }}
      onDrop={(e) => {
        setDragOver(false)
        for (const handler of dropHandlers) {
          const raw = e.dataTransfer.getData(handler.mime)
          if (!raw) continue
          const sourceId = parseDropId(raw)
          if (!sourceId || handler.reject?.(sourceId)) return
          e.preventDefault()
          handler.call?.(sourceId)
          return
        }
      }}
    >
      {!compact && (
        <button
          type="button"
          className="fx-folder-preview"
          onClick={() => onOpen(folder.id)}
          aria-label={t('folder_card.open_folder_aria', { name: folder.name })}
          style={{ '--fx-folder-accent': accent, background: folder.color } as React.CSSProperties}
        >
          <div className="fx-folder-tiles">
            {tiles.map((tile, i) => (
              <FolderTile key={`${folder.id}-tile-${i}`} tile={tile} overflow={i === 3 ? overflow : 0} />
            ))}
          </div>
          {total === 0 && (
            <span className="fx-folder-empty-label">{t('folder_card.empty')}</span>
          )}
        </button>
      )}
      <div className="fx-card-body">
        <header className="fx-card-head">
          {compact && (
            <span
              className="fx-folder-compact-mark"
              aria-hidden="true"
              style={{ color: accent, background: folder.color }}
            >
              <Icon d={I.folder} size={14} stroke={2.2} />
            </span>
          )}
          <div className="fx-card-head-text">
            <h3 className="fx-card-title">
              <FolderRapidView folder={folder} enabled={!!compact}>
                <button
                  type="button"
                  className="fx-card-title-link"
                  onClick={() => onOpen(folder.id)}
                >
                  {folder.has_password && (
                    <span
                      className="fx-folder-lock-icon"
                      aria-hidden="true"
                      data-tooltip={t('folder_card.locked_tooltip')}
                      data-tooltip-side="top"
                    >
                      <Icon d={I.lock} size={12} />
                    </span>
                  )}
                  {folder.name}
                </button>
              </FolderRapidView>
            </h3>
            <div className="fx-card-host">
              {t('folder_card.links_count', { count: folder.link_count })}
              {folder.folder_count > 0 && (
                <>
                  {' · '}
                  {t('folder_card.folders_count', { count: folder.folder_count })}
                </>
              )}
            </div>
          </div>
        </header>
        <footer className="fx-card-foot">
          <div className="fx-card-meta">
            <span className="fx-meta-stat" data-tooltip={t('folder_card.folder_label_tooltip')}>
              <Icon d={I.folder} size={13} /> {t('folder_card.folder_label')}
            </span>
          </div>
          <div className="fx-card-actions">
            {onEdit && (
              <button
                className="fx-iconbtn"
                data-tooltip={t('folder_card.edit_folder')}
                data-tooltip-side="top"
                aria-label={t('folder_card.edit_folder')}
                onClick={() => onEdit(folder)}
              >
                <Icon d={I.pen} size={14} />
              </button>
            )}
            <button
              className="fx-iconbtn fx-iconbtn-primary"
              data-tooltip={t('folder_card.open_folder')}
              data-tooltip-side="top"
              aria-label={t('folder_card.open_folder')}
              onClick={() => onOpen(folder.id)}
            >
              <Icon d={I.arrowR} size={14} stroke={2.2} />
            </button>
          </div>
        </footer>
      </div>
    </div>
  )
}

function folderCardClass(compact: boolean, dragOver: boolean, dragging: boolean): string {
  let className = 'fx-card fx-folder-card'
  if (compact) className += ' fx-folder-card-compact'
  if (dragOver) className += ' fx-card-drop-over'
  if (dragging) className += ' fx-card-dragging'
  return className
}

function folderTilePreview(ogSrc: string | undefined, faviconSrc: string | undefined, title: string): ReactNode {
  if (ogSrc) {
    return <img src={ogSrc} alt="" referrerPolicy="no-referrer" loading="lazy" decoding="async" />
  }
  if (faviconSrc) {
    return <img src={faviconSrc} alt="" referrerPolicy="no-referrer" loading="lazy" decoding="async" className="fx-folder-tile-favicon" />
  }
  return <span className="fx-folder-tile-letter">{(title[0] ?? '?').toUpperCase()}</span>
}

function FolderTile({ tile, overflow }: Readonly<{ tile: Tile; overflow: number }>) {
  if (tile.kind === 'empty') {
    return <div className="fx-folder-tile fx-folder-tile-empty" />
  }
  if (tile.kind === 'folder') {
    return (
      <div className="fx-folder-tile fx-folder-tile-subfolder" style={{ color: tile.data.color }}>
        <Icon d={I.folder} size={22} />
        {overflow > 0 && <span className="fx-folder-tile-more">+{overflow}</span>}
      </div>
    )
  }
  const link = tile.data
  const storeGeneration = useObjectStoreGeneration()
  const ogSrc = fileUrlWithStoreGeneration(storedImageSrc(link.og_image_url), storeGeneration)
  const faviconSrc = fileUrlWithStoreGeneration(storedImageSrc(link.favicon_url), storeGeneration)
  return (
    <div className="fx-folder-tile">
      {folderTilePreview(ogSrc, faviconSrc, link.title)}
      {overflow > 0 && <span className="fx-folder-tile-more">+{overflow}</span>}
    </div>
  )
}

// Mix link + subfolder previews into 4 slots. Links first (the more visual
// content), then subfolders. Pad with `empty` placeholders if neither fills
// the grid (only happens when both arrays are empty — handled separately
// with the "Pasta vazia" label).
function mixTiles(links: PreviewTile[], folders: PreviewFolderTile[]): Tile[] {
  const tiles: Tile[] = []
  for (const l of links) {
    if (tiles.length >= 4) break
    tiles.push({ kind: 'link', data: l })
  }
  for (const f of folders) {
    if (tiles.length >= 4) break
    tiles.push({ kind: 'folder', data: f })
  }
  while (tiles.length < 4) tiles.push({ kind: 'empty' })
  return tiles
}
