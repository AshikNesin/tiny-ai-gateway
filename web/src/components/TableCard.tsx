import type { ReactNode } from "react";
import { RotateCcw, type LucideIcon } from "lucide-react";
import { Button } from "@groot/ui/button";
import { Card } from "@groot/ui/card";
import { EmptyState, ErrorState } from "@groot/ui/empty-state";
import { SkeletonList } from "@groot/ui/loading-skeleton";
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@groot/ui/table";
import { cn } from "@groot/ui/lib/utils";
import { describeError } from "@groot/shell/lib/feedback";

export interface Column<T> {
  header: ReactNode;
  cell: (row: T) => ReactNode;
  className?: string;
}

/**
 * A card holding one table, with the shell's loading, error and empty states.
 * Every list page uses it, so they all behave the same while loading.
 */
export function TableCard<T>({
  columns,
  rows,
  rowKey,
  isLoading,
  error,
  onRetry,
  empty,
  onRowClick,
  rowClassName,
}: {
  columns: Column<T>[];
  rows: T[] | undefined;
  rowKey: (row: T) => string;
  /** Makes each row a button: clicked, or Enter when focused. */
  onRowClick?: (row: T) => void;
  rowClassName?: (row: T) => string | undefined;
  isLoading?: boolean;
  error?: unknown;
  onRetry?: () => void;
  empty: { icon: LucideIcon; title: string; description?: ReactNode; action?: ReactNode };
}) {
  let body: ReactNode;
  if (isLoading) body = <SkeletonList rows={3} />;
  else if (error && !rows)
    body = (
      <ErrorState
        title="Could not load this"
        description={describeError(error, "The gateway did not answer. Check it is running.")}
        action={
          onRetry && (
            <Button variant="outline" size="sm" onClick={onRetry}>
              <RotateCcw />
              Retry
            </Button>
          )
        }
      />
    );
  else if (!rows?.length) body = <EmptyState {...empty} />;
  else
    body = (
      <Table>
        <TableHeader>
          <TableRow>
            {columns.map((c, i) => (
              <TableHead key={i} className={c.className}>
                {c.header}
              </TableHead>
            ))}
          </TableRow>
        </TableHeader>
        <TableBody>
          {rows.map((row) => (
            <TableRow
              key={rowKey(row)}
              className={cn(onRowClick && "cursor-pointer focus-visible:bg-muted/50 focus-visible:outline-none", rowClassName?.(row))}
              tabIndex={onRowClick ? 0 : undefined}
              onClick={onRowClick && ((e) => {
                // A click on a control inside the row is that control's, not the row's.
                if ((e.target as HTMLElement).closest("button, a, input, [role=checkbox], [role=menuitem]")) return;
                onRowClick(row);
              })}
              onKeyDown={onRowClick && ((e) => {
                if (e.key === "Enter" && e.target === e.currentTarget) onRowClick(row);
              })}
            >
              {columns.map((c, i) => (
                <TableCell key={i} className={c.className}>
                  {c.cell(row)}
                </TableCell>
              ))}
            </TableRow>
          ))}
        </TableBody>
      </Table>
    );
  return <Card className="overflow-hidden p-0">{body}</Card>;
}
