import assert from 'node:assert/strict'
import test from 'node:test'
import { spotRerun, spotRerunReason } from './actions-reruns'

test('a spot interruption says what became of its job', () => {
  assert.equal(spotRerun('waiting'), 'Waiting for the run to finish')
  assert.equal(spotRerun('failed'), 'Not rerun')
  assert.equal(spotRerun('rerun'), 'Rerun started')
  assert.equal(spotRerun('no_job'), 'No job was running')
})

test('a reason does not repeat the state', () => {
  assert.equal(spotRerunReason('Not rerun: a newer run exists.'), 'A newer run exists.')
  assert.equal(spotRerunReason('The lost job was rerun.'), 'The lost job was rerun.')
  assert.equal(spotRerunReason(undefined), '')
})

test('a state from a newer server is not shown as a rerun', () => {
  assert.equal(spotRerun('later' as 'rerun'), 'Not checked')
})
