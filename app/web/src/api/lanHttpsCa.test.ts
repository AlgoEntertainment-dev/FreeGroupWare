import { describe, expect, it } from 'vitest'
import { CA_NOT_YET_NOTE } from './lanHttps'

describe('まだ認証局が無いとき', () => {
  it('取り出すと作ること・先に子機へ配れることを書き、警告を無視させる語を入れない', () => {
    expect(CA_NOT_YET_NOTE).toContain('作って')
    expect(CA_NOT_YET_NOTE).toContain('先に子機へ配って')
    for (const bad of ['無視', '続行']) expect(CA_NOT_YET_NOTE).not.toContain(bad)
  })
})
