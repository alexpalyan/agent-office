import React from 'react'

interface ErrorBoundaryProps {
  name: string
  children: React.ReactNode
}

interface ErrorBoundaryState {
  hasError: boolean
}

/**
 * Isolates a side panel, overlay, or permission card so one bad payload
 * logs an error and hides itself instead of blanking the whole office.
 */
export default class ErrorBoundary extends React.Component<ErrorBoundaryProps, ErrorBoundaryState> {
  state: ErrorBoundaryState = { hasError: false }

  static getDerivedStateFromError(): ErrorBoundaryState {
    return { hasError: true }
  }

  componentDidCatch(error: unknown, info: React.ErrorInfo): void {
    console.error(`[ErrorBoundary:${this.props.name}]`, error, info.componentStack)
  }

  render(): React.ReactNode {
    if (this.state.hasError) return null
    return this.props.children
  }
}
