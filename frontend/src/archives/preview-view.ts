namespace deckLabArchivePreview {
  const {h, Component} = window.preact;

  export interface ArchiveCursor {file?: string; off?: number; before?: number; after?: number; seek?: number; tail?: number}
  export interface ArchiveRange {start: number; end: number; size: number}
  export interface ArchiveLine {file: string; off: number; archiveOff: number; text: string; element?: HTMLDivElement | null}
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
    selected: boolean;
    choose: (line: ArchiveLine) => void;
  }

  class ArchiveLineView extends Component<ArchiveLineProps> {
    private attach = (element: HTMLDivElement | null) => {
      this.props.line.element = element;
      if (element) this.paintText(element);
    };

    private paintText(element: HTMLDivElement) {
      element.textContent = '';
      window.DeckLabShellHighlight.render(element, this.props.line.text, this.props.query);
    }

    shouldComponentUpdate(next: ArchiveLineProps) {
      return next.selected !== this.props.selected || next.query !== this.props.query;
    }

    componentDidUpdate(previous: ArchiveLineProps) {
      const {line, query} = this.props;
      if (line.element && previous.query !== query) this.paintText(line.element);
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
    selected?: ArchiveLine;
    choose: ArchiveLineProps['choose'];
  }

  export class ArchivePageView extends Component<ArchivePageProps> {
    private attach = (element: HTMLDivElement | null) => { this.props.block.element = element; };

    shouldComponentUpdate(next: ArchivePageProps) {
      return next.lines !== this.props.lines || next.selected !== this.props.selected || next.query !== this.props.query;
    }

    render({lines, query, selected, choose}: ArchivePageProps) {
      return h('div', {ref:this.attach}, lines.map((line, index) =>
        h(ArchiveLineView, {key:index, line, query, selected:line === selected, choose})));
    }
  }
}
