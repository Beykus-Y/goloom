// A blind, locally generated control. Never put the key into the evaluated chat.
import {randomInt} from 'node:crypto';
import {writeFileSync} from 'node:fs';
import {crc32,deflateSync} from 'node:zlib';
const path=process.argv[2];if(!path)throw Error('Usage: node scripts/tests/pulse-visual-challenge.mjs /tmp/probe.png');
const palette=[['красный',235,42,45],['зелёный',36,178,65],['синий',40,93,221],['жёлтый',255,220,38],['розовый',236,57,195],['оранжевый',250,134,41]];
const shapes=['круг','квадрат','треугольник'],cells=Array.from({length:6},()=>[palette[randomInt(palette.length)],shapes[randomInt(3)]]);
const W=288,H=192,row=W*3+1,rows=Buffer.alloc(row*H);
for(let y=0;y<H;y++)for(let x=0;x<W;x++){
 const [c,shape]=cells[Math.floor(y/96)*3+Math.floor(x/96)],xx=x%96-48,yy=y%96-48;
 const inside=shape==='круг' ? xx*xx+yy*yy<=32*32 : shape==='квадрат' ? Math.abs(xx)<=28&&Math.abs(yy)<=28 : yy>=-32&&yy<=30&&Math.abs(xx)<=(yy+32)*.53;
 const pos=y*row+1+x*3;for(let i=0;i<3;i++)rows[pos+i]=inside?c[i+1]:20;
}
const head=Buffer.alloc(13);head.writeUInt32BE(W);head.writeUInt32BE(H,4);head[8]=8;head[9]=2;
function chunk(type,data){const key=Buffer.from(type),b=Buffer.alloc(data.length+12);b.writeUInt32BE(data.length);key.copy(b,4);data.copy(b,8);b.writeUInt32BE(crc32(Buffer.concat([key,data])),b.length-4);return b}
writeFileSync(path,Buffer.concat([Buffer.from('89504e470d0a1a0a','hex'),chunk('IHDR',head),chunk('IDAT',deflateSync(rows)),chunk('IEND',Buffer.alloc(0))]),{flag:'wx',mode:0o600});
console.log('Локальный ключ, НЕ копировать в чат:',cells.map(([c,s])=>c[0]+':'+s).join(' | '));
