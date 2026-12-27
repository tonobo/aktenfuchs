/* eslint-disable no-restricted-syntax -- a gallery for developers, left out of production builds */
import { FolderIcon, PencilIcon, TagIcon, Trash2Icon } from 'lucide-react'
import { useState, type ReactNode } from 'react'
import {
  Badge, Banner, Button, Card, Checkbox, CheckMark, Chip, Combobox, ConfirmDialog, Dialog, EmptyState, Field, FilterChip, IconButton, Input, Kbd, Menu, MenuItem, MenuSeparator,
  MultiCombobox, Page, Popover, Progress, Segmented, Select, Sheet, Skeleton, Spinner, Switch, Table, Tabs, Textarea, toast, toastUndo,
} from '@/ui'

const OPTIONS = ['Wohnung', 'Nebenkosten', 'Steuer 2026', 'Garantie', 'Auto'].map((label, i) => ({ value: String(i), label, color: ['#8a6a4a', '#b58a1b', '#2f7d64', '#5b6fb5', '#3b82a0'][i] }))

function Row({ title, children }: { title: string; children: ReactNode }) {
  return (
    <section className="border-t border-line py-6">
      <h2 className="mb-4 text-sm text-ink-2">{title}</h2>
      <div className="flex flex-wrap items-start gap-4">{children}</div>
    </section>
  )
}

export function DevUi() {
  const [on, setOn] = useState(true)
  const [open, setOpen] = useState<'dialog' | 'sheet' | 'confirm' | null>(null)
  const [view, setView] = useState<'list' | 'grid'>('list')
  const [one, setOne] = useState<string | null>('0')
  const [many, setMany] = useState<string[]>(['1', '2'])
  const [sort, setSort] = useState<{ key: string; dir: 'asc' | 'desc' }>({ key: 'title', dir: 'asc' })
  const close = () => setOpen(null)
  return (
    <div className="min-h-dvh bg-sheet">
      <Page title="Components" meta="src/ui" width="text">
        <Row title="Button">
          <Button variant="primary">Primary</Button><Button>Secondary</Button><Button variant="quiet">Quiet</Button><Button variant="danger">Danger</Button>
          <Button variant="primary" busy>Busy</Button><Button disabled>Disabled</Button><Button size="sm" icon={<TagIcon />}>Small</Button><Button size="lg" variant="primary">Large</Button>
          <IconButton label="Edit"><PencilIcon /></IconButton><IconButton label="Edit" active><PencilIcon /></IconButton><Spinner />
        </Row>
        <Row title="Field, Input, Select, Combobox">
          <div className="grid w-full gap-5 md:grid-cols-2">
            <Field label="Title" hint="As it appears in the archive"><Input defaultValue="Stromrechnung November" /></Field>
            <Field label="Date" error="Please enter a date"><Input type="date" /></Field>
            <Field label="Category"><Select><option>Strom</option><option>Wasser</option></Select></Field>
            <Field label="Correspondent"><Combobox options={OPTIONS} value={one} onChange={setOne} onCreate={(name) => toast({ title: `Create ${name}` })} placeholder="Choose" /></Field>
            <Field label="Tags" className="md:col-span-2"><MultiCombobox options={OPTIONS} value={many} onChange={setMany} onCreate={(name) => toast({ title: `Create ${name}` })} placeholder="Add tags" /></Field>
            <Field label="Note" className="md:col-span-2"><Textarea defaultValue="Grows with its content" /></Field>
            <Switch label="Without AI" hint="Never sent to a provider" checked={on} onCheckedChange={setOn} />
            <Checkbox label="Remember" checked={on} onCheckedChange={setOn} />
          </div>
        </Row>
        <Row title="Segmented, FilterChip, Chip, Badge">
          <Segmented label="View" value={view} onChange={setView} options={[{ value: 'list', label: 'List' }, { value: 'grid', label: 'Grid' }]} />
          <FilterChip active>Shared with me</FilterChip>
          <Popover trigger={<FilterChip icon={<TagIcon />}>Tags</FilterChip>}>Content of the popover</Popover>
          <Chip color="#2f7d64" onRemove={() => undefined}>Steuer 2026</Chip><Chip color="#b58a1b" suggested>Nebenkosten</Chip>
          <Badge>Neutral</Badge><Badge tone="fox">Fox</Badge><Badge tone="spruce">Spruce</Badge><Badge tone="warn">Warn</Badge><Badge tone="danger">Danger</Badge><Kbd>K</Kbd>
          <CheckMark label="Select" checked={on} onCheckedChange={setOn} /><CheckMark label="Select" checked="indeterminate" onCheckedChange={setOn} />
        </Row>
        <Row title="Overlays and toasts">
          <Button onClick={() => setOpen('dialog')}>Dialog</Button><Button onClick={() => setOpen('sheet')}>Sheet</Button><Button onClick={() => setOpen('confirm')}>Confirm</Button>
          <Menu trigger={<Button>Menu</Button>}><MenuItem icon={<PencilIcon />} shortcut="E">Edit</MenuItem><MenuItem icon={<FolderIcon />}>Move</MenuItem><MenuSeparator /><MenuItem icon={<Trash2Icon />} danger>Delete</MenuItem></Menu>
          <Button onClick={() => toastUndo('In den Papierkorb gelegt', () => undefined)}>Toast with undo</Button><Button onClick={() => toast({ title: 'Keine Verbindung zum Server.', tone: 'error' })}>Error toast</Button>
        </Row>
        <Row title="Tabs"><Tabs label="Panels" className="w-full" items={[{ value: 'a', label: 'History', count: 4, content: 'History' }, { value: 'b', label: 'Origin', content: 'Origin' }, { value: 'c', label: 'Links', content: 'Links' }]} /></Row>
        <Row title="Table">
          <div className="w-full">
            <Table caption="Bills" rowKey={(r) => r.title} sort={sort} onSort={setSort} rows={[{ title: 'Stromrechnung', from: 'Stadtwerke', amount: '89,90 €' }, { title: 'Internet', from: 'Funkwerk', amount: '1.139,95 €' }]} columns={[{ key: 'title', header: 'Title', cell: (r) => <strong>{r.title}</strong>, sortable: true }, { key: 'from', header: 'From', cell: (r) => r.from, wideOnly: true }, { key: 'amount', header: 'Amount', cell: (r) => r.amount, align: 'end', sortable: true }]} />
          </div>
        </Row>
        <Row title="Banner, Progress, Skeleton">
          <Banner title="Info">Something to know.</Banner><Banner tone="warn" title="Attachment missing" action={<Button size="sm">Upload</Button>}>The mail only has a link.</Banner><Banner tone="danger">Could not read the file.</Banner>
          <Progress label="Progress" value={64} className="w-full" /><Skeleton className="h-10 w-full" />
        </Row>
        <Row title="Card, EmptyState"><Card interactive className="p-5">A sheet of paper</Card><EmptyState art={<FolderIcon />} title="Nothing here" action={<Button variant="primary">Upload</Button>}>Say how things get here.</EmptyState></Row>
      </Page>
      <Dialog open={open === 'dialog'} onOpenChange={close} title="Share document" description="Everyone in the group can see it." footer={<><Button variant="quiet" onClick={close}>Cancel</Button><Button variant="primary" onClick={close}>Share</Button></>}>
        <Field label="With"><Combobox options={OPTIONS} value={one} onChange={setOne} /></Field>
      </Dialog>
      <Sheet open={open === 'sheet'} onOpenChange={close} title="Filter" footer={<Button variant="primary" onClick={close}>Show 12 documents</Button>}><Field label="Tags"><MultiCombobox options={OPTIONS} value={many} onChange={setMany} /></Field></Sheet>
      <ConfirmDialog open={open === 'confirm'} onOpenChange={close} title="Delete for good?" description="The file and its history are gone after this." confirmLabel="Delete" onConfirm={close} />
    </div>
  )
}
