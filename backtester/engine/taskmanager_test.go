package engine

import (
	"testing"
	"time"
	"uuid"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/backtester/data"
	"github.com/thrasher-corp/gocryptotrader/backtester/eventhandlers/eventholder"
	"github.com/thrasher-corp/gocryptotrader/backtester/eventhandlers/statistics"
	"github.com/thrasher-corp/gocryptotrader/backtester/eventhandlers/strategies/binancecashandcarry"
	gctcommon "github.com/thrasher-corp/gocryptotrader/common"
)

func TestSetupRunManager(t *testing.T) {
	t.Parallel()
	rm := NewTaskManager()
	if rm == nil {
		t.Errorf("received '%v' expected '%v'", rm, "&TaskManager{}")
	}
}

func TestAddRun(t *testing.T) {
	t.Parallel()
	rm := NewTaskManager()
	err := rm.AddTask(nil)
	assert.ErrorIs(t, err, gctcommon.ErrNilPointer)

	bt := &BackTest{}
	err = rm.AddTask(bt)
	assert.NoError(t, err)

	if bt.MetaData.ID == uuid.Nil() {
		t.Errorf("received '%v' expected '%v'", bt.MetaData.ID, "a random ID")
	}
	if len(rm.tasks) != 1 {
		t.Errorf("received '%v' expected '%v'", len(rm.tasks), 1)
	}

	err = rm.AddTask(bt)
	assert.ErrorIs(t, err, errTaskAlreadyMonitored)

	if len(rm.tasks) != 1 {
		t.Errorf("received '%v' expected '%v'", len(rm.tasks), 1)
	}

	rm = nil
	err = rm.AddTask(bt)
	assert.ErrorIs(t, err, gctcommon.ErrNilPointer)
}

func TestGetSummary(t *testing.T) {
	t.Parallel()
	rm := NewTaskManager()
	id := uuid.NewV4()

	_, err := rm.GetSummary(id)
	assert.ErrorIs(t, err, errTaskNotFound)

	bt := &BackTest{
		Strategy:  &binancecashandcarry.Strategy{},
		Statistic: &statistics.Statistic{},
	}
	err = rm.AddTask(bt)
	assert.NoError(t, err)

	sum, err := rm.GetSummary(bt.MetaData.ID)
	assert.NoError(t, err)

	if sum.MetaData.ID != bt.MetaData.ID {
		t.Errorf("received '%v' expected '%v'", sum.MetaData.ID, bt.MetaData.ID)
	}

	rm = nil
	_, err = rm.GetSummary(id)
	assert.ErrorIs(t, err, gctcommon.ErrNilPointer)
}

func TestList(t *testing.T) {
	t.Parallel()
	rm := NewTaskManager()
	list, err := rm.List()
	assert.NoError(t, err)

	if len(list) != 0 {
		t.Errorf("received '%v' expected '%v'", len(list), 0)
	}

	bt := &BackTest{
		Strategy:  &binancecashandcarry.Strategy{},
		Statistic: &statistics.Statistic{},
	}
	err = rm.AddTask(bt)
	assert.NoError(t, err)

	list, err = rm.List()
	assert.NoError(t, err)

	if len(list) != 1 {
		t.Errorf("received '%v' expected '%v'", len(list), 1)
	}

	rm = nil
	_, err = rm.List()
	assert.ErrorIs(t, err, gctcommon.ErrNilPointer)
}

func TestStopTask(t *testing.T) {
	t.Parallel()
	rm := NewTaskManager()
	list, err := rm.List()
	require.NoError(t, err, "List must not error")
	assert.Empty(t, list, "List should return no tasks")

	id := uuid.NewV4()

	_, err = rm.StopTask(id)
	assert.ErrorIs(t, err, errTaskNotFound)

	bt := &BackTest{
		Strategy:  &fakeStrat{},
		Statistic: &fakeStats{},
		Reports:   &fakeReport{},
		shutdown:  make(chan struct{}),
	}
	startOrderManager(t, bt)
	err = rm.AddTask(bt)
	require.NoError(t, err, "AddTask must not error")

	_, err = rm.StopTask(bt.MetaData.ID)
	assert.ErrorIs(t, err, errTaskHasNotRan)
	assert.True(t, bt.orderManager.IsRunning(), "StopTask should not stop the order manager of a task that has not started")

	bt.m.Lock()
	bt.MetaData.DateStarted = time.Now()
	bt.m.Unlock()
	summary, err := rm.StopTask(bt.MetaData.ID)
	require.NoError(t, err, "StopTask must not error")
	require.Equal(t, &TaskSummary{MetaData: bt.MetaData}, summary, "StopTask must return the stopped task's summary")
	assert.True(t, summary.MetaData.Closed, "StopTask's summary should show the task closed")
	assert.False(t, bt.orderManager.IsRunning(), "StopTask should stop the order manager")

	_, err = rm.StopTask(bt.MetaData.ID)
	assert.ErrorIs(t, err, errAlreadyRan)

	rm = nil
	_, err = rm.StopTask(id)
	assert.ErrorIs(t, err, gctcommon.ErrNilPointer)

	t.Run("stop error", func(t *testing.T) {
		t.Parallel()
		manager := NewTaskManager()
		failing := &BackTest{
			Strategy:            &fakeStrat{},
			Statistic:           &fakeStats{},
			Reports:             failingReport{},
			shutdown:            make(chan struct{}),
			hasProcessedAnEvent: true,
		}
		require.NoError(t, manager.AddTask(failing), "AddTask must not error")
		failing.m.Lock()
		failing.MetaData.DateStarted = time.Now()
		failing.m.Unlock()
		summary, err := manager.StopTask(failing.MetaData.ID)
		assert.ErrorIs(t, err, errGenerateReport, "StopTask should return the stop's error")
		assert.Nil(t, summary, "StopTask should return no summary when the stop fails")
	})
}

func TestStopAllRuns(t *testing.T) {
	t.Parallel()
	rm := NewTaskManager()
	stoppedRuns, err := rm.StopAllTasks()
	assert.NoError(t, err)

	if len(stoppedRuns) != 0 {
		t.Errorf("received '%v' expected '%v'", len(stoppedRuns), 0)
	}

	bt := &BackTest{
		Strategy:  &binancecashandcarry.Strategy{},
		Statistic: &fakeStats{},
		Reports:   &fakeReport{},
		shutdown:  make(chan struct{}),
	}
	startOrderManager(t, bt)
	err = rm.AddTask(bt)
	assert.NoError(t, err)

	bt.m.Lock()
	bt.MetaData.DateStarted = time.Now()
	bt.m.Unlock()
	stoppedRuns, err = rm.StopAllTasks()
	assert.NoError(t, err)

	if len(stoppedRuns) != 1 {
		t.Errorf("received '%v' expected '%v'", len(stoppedRuns), 1)
	}
	assert.False(t, bt.orderManager.IsRunning(), "StopAllTasks should stop the order manager")

	rm = nil
	_, err = rm.StopAllTasks()
	assert.ErrorIs(t, err, gctcommon.ErrNilPointer)
}

func TestStartRun(t *testing.T) {
	t.Parallel()

	newTask := func() *BackTest {
		return &BackTest{
			Strategy:   &binancecashandcarry.Strategy{},
			EventQueue: &eventholder.Holder{},
			DataHolder: &data.HandlerHolder{},
			Statistic:  &statistics.Statistic{},
			shutdown:   make(chan struct{}),
		}
	}

	t.Run("task not found", func(t *testing.T) {
		t.Parallel()
		rm := NewTaskManager()
		id := uuid.NewV4()
		err := rm.StartTask(id)
		assert.ErrorIs(t, err, errTaskNotFound)
	})

	t.Run("start success path", func(t *testing.T) {
		t.Parallel()
		rm := NewTaskManager()
		bt := newTask()
		require.NoError(t, rm.AddTask(bt))
		require.NoError(t, rm.StartTask(bt.MetaData.ID))
	})

	t.Run("running path", func(t *testing.T) {
		t.Parallel()
		rm := NewTaskManager()
		bt := newTask()
		require.NoError(t, rm.AddTask(bt))

		bt.m.Lock()
		bt.MetaData.DateStarted = time.Now()
		bt.MetaData.Closed = false
		bt.m.Unlock()

		err := rm.StartTask(bt.MetaData.ID)
		assert.ErrorIs(t, err, errTaskIsRunning)
	})

	t.Run("already ran path", func(t *testing.T) {
		t.Parallel()
		rm := NewTaskManager()
		bt := newTask()
		require.NoError(t, rm.AddTask(bt))

		bt.m.Lock()
		bt.MetaData.DateEnded = time.Now()
		bt.MetaData.Closed = true
		bt.shutdown = make(chan struct{})
		bt.m.Unlock()

		err := rm.StartTask(bt.MetaData.ID)
		assert.ErrorIs(t, err, errAlreadyRan)
	})

	t.Run("nil manager", func(t *testing.T) {
		t.Parallel()
		id := uuid.NewV4()
		var rm *TaskManager
		err := rm.StartTask(id)
		assert.ErrorIs(t, err, gctcommon.ErrNilPointer)
	})
}

func TestStartAllRuns(t *testing.T) {
	t.Parallel()
	rm := NewTaskManager()
	startedRuns, err := rm.StartAllTasks()
	assert.NoError(t, err)

	if len(startedRuns) != 0 {
		t.Errorf("received '%v' expected '%v'", len(startedRuns), 0)
	}

	bt := &BackTest{
		Strategy:   &binancecashandcarry.Strategy{},
		EventQueue: &eventholder.Holder{},
		DataHolder: &data.HandlerHolder{},
		Statistic:  &statistics.Statistic{},
		shutdown:   make(chan struct{}),
	}
	err = rm.AddTask(bt)
	assert.NoError(t, err)

	startedRuns, err = rm.StartAllTasks()
	assert.NoError(t, err)

	if len(startedRuns) != 1 {
		t.Errorf("received '%v' expected '%v'", len(startedRuns), 1)
	}

	rm = nil
	_, err = rm.StartAllTasks()
	assert.ErrorIs(t, err, gctcommon.ErrNilPointer)
}

func TestClearRun(t *testing.T) {
	t.Parallel()
	rm := NewTaskManager()

	id := uuid.NewV4()

	err := rm.ClearTask(id)
	assert.ErrorIs(t, err, errTaskNotFound)

	bt := &BackTest{
		Strategy:   &binancecashandcarry.Strategy{},
		EventQueue: &eventholder.Holder{},
		DataHolder: &data.HandlerHolder{},
		Statistic:  &statistics.Statistic{},
		shutdown:   make(chan struct{}),
	}
	startOrderManager(t, bt)
	err = rm.AddTask(bt)
	assert.NoError(t, err)

	bt.m.Lock()
	bt.MetaData.DateStarted = time.Now()
	bt.m.Unlock()
	err = rm.ClearTask(bt.MetaData.ID)
	assert.ErrorIs(t, err, errCannotClear)
	assert.True(t, bt.orderManager.IsRunning(), "ClearTask should not stop the order manager of a running task")

	bt.m.Lock()
	bt.MetaData.DateStarted = time.Time{}
	bt.m.Unlock()
	err = rm.ClearTask(bt.MetaData.ID)
	assert.NoError(t, err)
	assert.False(t, bt.orderManager.IsRunning(), "ClearTask should stop the order manager of a task that never ran")
	assert.ErrorIs(t, bt.ExecuteStrategy(false), errAlreadyRan, "a cleared task should not start without its order manager")

	list, err := rm.List()
	assert.NoError(t, err)

	if len(list) != 0 {
		t.Errorf("received '%v' expected '%v'", len(list), 0)
	}

	rm = nil
	err = rm.ClearTask(id)
	assert.ErrorIs(t, err, gctcommon.ErrNilPointer)
}

func TestClearAllRuns(t *testing.T) {
	t.Parallel()
	rm := NewTaskManager()

	clearedRuns, remainingRuns, err := rm.ClearAllTasks()
	if len(clearedRuns) != 0 {
		t.Errorf("received '%v' expected '%v'", len(clearedRuns), 0)
	}
	if len(remainingRuns) != 0 {
		t.Errorf("received '%v' expected '%v'", len(remainingRuns), 0)
	}
	assert.NoError(t, err)

	bt := &BackTest{
		Strategy:   &binancecashandcarry.Strategy{},
		EventQueue: &eventholder.Holder{},
		DataHolder: &data.HandlerHolder{},
		Statistic:  &statistics.Statistic{},
		shutdown:   make(chan struct{}),
	}
	startOrderManager(t, bt)
	err = rm.AddTask(bt)
	assert.NoError(t, err)

	bt.m.Lock()
	bt.MetaData.DateStarted = time.Now()
	bt.m.Unlock()
	clearedRuns, remainingRuns, err = rm.ClearAllTasks()
	if len(clearedRuns) != 0 {
		t.Errorf("received '%v' expected '%v'", len(clearedRuns), 0)
	}
	if len(remainingRuns) != 1 {
		t.Errorf("received '%v' expected '%v'", len(remainingRuns), 1)
	}
	assert.NoError(t, err)
	assert.True(t, bt.orderManager.IsRunning(), "ClearAllTasks should not stop the order manager of a running task")

	bt.m.Lock()
	bt.MetaData.DateStarted = time.Time{}
	bt.m.Unlock()
	clearedRuns, remainingRuns, err = rm.ClearAllTasks()
	if len(clearedRuns) != 1 {
		t.Errorf("received '%v' expected '%v'", len(clearedRuns), 1)
	}
	assert.False(t, bt.orderManager.IsRunning(), "ClearAllTasks should stop the order manager of a task that never ran")
	assert.ErrorIs(t, bt.ExecuteStrategy(false), errAlreadyRan, "a cleared task should not start without its order manager")
	if len(remainingRuns) != 0 {
		t.Errorf("received '%v' expected '%v'", len(remainingRuns), 0)
	}
	assert.NoError(t, err)

	list, err := rm.List()
	assert.NoError(t, err)

	if len(list) != 0 {
		t.Errorf("received '%v' expected '%v'", len(list), 0)
	}

	rm = nil
	_, _, err = rm.ClearAllTasks()
	assert.ErrorIs(t, err, gctcommon.ErrNilPointer)
}
