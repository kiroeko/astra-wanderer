import React from 'react';

export function Badge({ tone = 'neutral', children }) {
  return <span className={`badge ${tone}`}>{children}</span>;
}

export function Table({ headers, rows, empty = '暂无记录' }) {
  return <div className="table-scroll"><table><thead><tr>{headers.map((header) => <th key={header}>{header}</th>)}</tr></thead>
    <tbody>{rows.length ? rows : <tr><td className="empty" colSpan={headers.length}>{empty}</td></tr>}</tbody>
  </table></div>;
}

export function Card({ title, action, children, className = '' }) {
  return <section className={`card ${className}`}><div className="card-heading"><h2>{title}</h2>{action}</div>{children}</section>;
}
