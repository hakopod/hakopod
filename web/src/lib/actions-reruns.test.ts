import assert from 'node:assert/strict'
import test from 'node:test'
import { spotRerun } from './actions-reruns'

test('a spot interruption says what became of its job', () => {
  assert.equal(spotRerun('waiting'), 'Waiting for the run to finish')
  assert.equal(spotRerun('failed'), 'Not rerun')
  assert.equal(spotRerun('no_job'), 'No job was running')
})

test('a state from a newer server is not shown as a rerun', () => {
  assert.equal(spotRerun('later' as 'rerun'), 'Not checked')
})
