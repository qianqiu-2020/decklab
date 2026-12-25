import {render as renderShellText} from '../terminal-text/shell-highlight';
import type {grubPreview} from './grub';

const {h, Component} = window.preact;

export interface ArchiveCursor {file?: string; off?: number; before?: number; after?: number; seek?: number; tail?: number}
export interface ArchiveRange {start: number; end: number; size: number}
export interface ArchiveLine {
  file: string;
  off: number;
  archiveOff: number;
  text: string;
  grub?: ReturnType<typeof grubPreview>;
  element?: HTMLDivElement | null;
}
export interface ArchiveBlock {
  id: number;
  element?: HTMLDivElement | null;
  lines: ArchiveLine[];
  previous?: ArchiveCursor;
  next?: ArchiveCursor;
  range?: ArchiveRange;
}

interface ArchiveLineProps {
  line: ArchiveLine;
  query: string;
  rawGrub?: boolean;
  selected: boolean;
  choose: (line: ArchiveLine) => void;
}

class ArchiveLineView extends Component<ArchiveLineProps> {
  private attach = (element: HTMLDivElement | null) => {
    this.props.line.element = element;
    if (element) this.paintText(element);
  };

  private paintText(element: HTMLDivElement) {
    const {line, query, rawGrub} = this.props;
    const display = rawGrub ? undefined : line.grub;
    element.textContent = '';
    // Show the original line when a search hits a collapsed redraw.
    const needle = query.toLowerCase();
    if (!display || (needle && line.text.toLowerCase().includes(needle)
        && !display.stamp.includes(needle) && !display.content.toLowerCase().includes(needle))) {
      renderShellText(element, line.text, query);
      return;
    }
    renderShellText(element, display.stamp, query);
    const content = document.createElement('span');
    content.className = 'archive-grub';
    renderShellText(content, display.content, query);
    element.appendChild(content);
  }

  shouldComponentUpdate(next: ArchiveLineProps) {
    return next.selected !== this.props.selected || next.query !== this.props.query
      || (!!next.line.grub && next.rawGrub !== this.props.rawGrub);
  }

  componentDidUpdate(previous: ArchiveLineProps) {
    const {line, query} = this.props;
    if (line.element && (previous.query !== query || previous.rawGrub !== this.props.rawGrub)) this.paintText(line.element);
  }

  render({selected}: ArchiveLineProps) {
    return h('div', {className:'archive-line', 'data-i18n-ignore':'',
      'aria-current':selected ? 'true' : undefined, ref:this.attach, onClick:() => this.props.choose(this.props.line)});
  }
}

interface ArchivePageProps {
  block: ArchiveBlock;
  lines: ArchiveLine[];
  query: string;
  rawGrub?: boolean;
  selected?: ArchiveLine;
  choose: ArchiveLineProps['choose'];
}

export class ArchivePageView extends Component<ArchivePageProps> {
  private attach = (element: HTMLDivElement | null) => { this.props.block.element = element; };

  shouldComponentUpdate(next: ArchivePageProps) {
    return next.lines !== this.props.lines || next.selected !== this.props.selected || next.query !== this.props.query
      || next.rawGrub !== this.props.rawGrub;
  }

  render({lines, query, rawGrub, selected, choose}: ArchivePageProps) {
    return h('div', {ref:this.attach}, lines.map((line, index) =>
      h(ArchiveLineView, {key:index, line, query, rawGrub, selected:line === selected, choose})));
  }
}
