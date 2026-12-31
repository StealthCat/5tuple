'use strict';

const columns = [
  { key: 'device', label: 'Device' },
  { key: 'records', label: 'Records', numeric: true, format: FlowUI.format.count, max: 98240 },
  { key: 'address', label: 'Address', className: 'address' },
  { key: 'network', label: 'Network', badge: true },
  { key: 'peers', label: 'Peers', numeric: true, format: FlowUI.format.count },
  { key: 'bytes', label: 'Reported octets', numeric: true, format: FlowUI.format.bytes },
  { key: 'seen', label: 'Last seen (UTC)' }
];

const rows = Array.from({ length: 50000 }, (_, i) => {
  const type = i % 8;
  const records = Math.floor(98240 / (1 + Math.floor(i / 2) * 0.23));
  return {
    id: i,
    device: ['Studio Mac', 'Backup NAS', 'Lobby AP', 'Office PC', 'Media hub', 'Lab server', 'Camera', 'Tablet'][type]
      + ' ' + String(1 + Math.floor(i / 8)).padStart(2, '0'),
    address: i % 5 === 2 ? '2001:0db8:0000:0000:0000:0000:0000:' + i.toString(16).padStart(4, '0') :
      i < 250 ? '192.0.2.' + (i + 1) : '2001:db8::' + i.toString(16),
    network: ['Studio', 'Storage', 'Guest', 'Office', 'Media', 'Lab', 'Security', null][type],
    records,
    peers: Math.min(records, 15 + ((i + 3) * 67) % 231),
    bytes: i % 7 === 3 ? null : records * (1263 + (i * 791) % 8000),
    seen: new Date(Date.UTC(2026, 11, 1, 12, 59, 58 - i * 71 % 3590)).toISOString().slice(11, 19)
  };
});

investigationTable(document.querySelector('.investigation'), columns, localPages(rows, columns, 100));
