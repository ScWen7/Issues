import { useState, type ComponentPropsWithoutRef } from 'react'
import ReactMarkdown from 'react-markdown'
import rehypeHighlight from 'rehype-highlight'
import remarkGfm from 'remark-gfm'
import { Check, Copy, FileCode2 } from 'lucide-react'

interface MarkdownRendererProps {
  content: string
  className?: string
}

function extractText(node: unknown): string {
  if (typeof node === 'string') return node
  if (typeof node === 'number') return String(node)
  if (Array.isArray(node)) return node.map(extractText).join('')
  if (node && typeof node === 'object' && 'props' in node) {
    const props = (node as { props?: { children?: unknown } }).props
    return extractText(props?.children)
  }
  return ''
}

function CodeBlock({
  className,
  children,
  ...rest
}: ComponentPropsWithoutRef<'code'> & { inline?: boolean }) {
  const [copied, setCopied] = useState(false)
  const match = /language-([\w-]+)/.exec(className || '')
  const rawText = extractText(children).replace(/\n$/, '')
  const isBlock = Boolean(match) || rawText.includes('\n')

  if (!isBlock) {
    return (
      <code className="md-inline-code" {...rest}>
        {children}
      </code>
    )
  }

  const lang = match?.[1] || 'text'
  const lineCount = rawText.split('\n').length

  async function handleCopy() {
    try {
      await navigator.clipboard.writeText(rawText)
      setCopied(true)
      setTimeout(() => setCopied(false), 1600)
    } catch {
      // Ignore clipboard failure.
    }
  }

  return (
    <div className="md-code-block">
      <div className="md-code-head">
        <span style={{ display: 'inline-flex', alignItems: 'center', gap: 6 }}>
          <FileCode2 size={12} />
          <span className="mono">{lang}</span>
          <span>· {lineCount} 行</span>
        </span>
        <button
          type="button"
          className="md-code-copy"
          onClick={() => void handleCopy()}
          title="复制代码"
        >
          {copied ? <Check size={12} /> : <Copy size={12} />}
          <span>{copied ? '已复制' : '复制'}</span>
        </button>
      </div>
      <pre>
        <code className={className} {...rest}>
          {children}
        </code>
      </pre>
    </div>
  )
}

export function MarkdownRenderer({ content, className }: MarkdownRendererProps) {
  return (
    <div className={`md-prose ${className ?? ''}`}>
      <ReactMarkdown
        remarkPlugins={[remarkGfm]}
        rehypePlugins={[[rehypeHighlight, { detect: true, ignoreMissing: true }]]}
        components={{
          code: CodeBlock,
          pre: ({ children }) => <>{children}</>,
          a: ({ href, children, ...props }) => (
            <a href={href} target="_blank" rel="noreferrer" {...props}>
              {children}
            </a>
          ),
          table: ({ children, ...props }) => (
            <div className="md-table-wrap">
              <table {...props}>{children}</table>
            </div>
          ),
        }}
      >
        {content}
      </ReactMarkdown>
    </div>
  )
}
