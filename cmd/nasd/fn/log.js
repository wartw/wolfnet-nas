// Writes one line for each run of the function, and its errors with their place.
const what = e => e?.request ? e.request.method + ' ' + new URL(e.request.url).pathname + (e.response ? ' ' + e.response.status : '') : e?.cron !== undefined ? '定時 ' + e.cron : e?.queue ? '新檔案 ' + e.batchSize + ' 個' : '執行';
const bad = { exceededCpu: '超過時間上限', exceededMemory: '超過記憶體上限', canceled: '連線中斷', exception: '發生錯誤' };
export default {
  tail(l) {
    for (const x of l) {
      console.log('» ' + what(x.event) + (x.outcome === 'ok' ? '' : '：' + (bad[x.outcome] ?? x.outcome)) + (x.wallTime ? '（' + x.wallTime + ' 毫秒）' : ''));
      for (const e of x.exceptions ?? []) console.log(('✗ ' + e.name + ': ' + e.message + (e.stack ? '\n' + e.stack : '')).replaceAll('file:///bundle/', ''));
    }
  },
};
