namespace Astra.Network;

public sealed partial class GameClient
{
    private readonly PredictionOutputs _outputs;
    private readonly Func<PredictionOrigin, bool> _hasPendingPredictionInput;
    private bool _publishingOutputChanges;

    /// <summary>Room effects from the latest Update that still need presentation.</summary>
    /// <remarks>Use Events for authoritative gameplay and PresentationEvents for visuals and audio.</remarks>
    public ReadOnlySpan<WorldNotice> PresentationEvents => _outputs.Presentation;

    public event Action<SpawnPrediction>? PredictedSpawnChanged;
    public event Action<EffectPrediction>? PredictedEffectChanged;

    /// <summary>Reserve a stable visual handle for an entity predicted from a queued local input.</summary>
    /// <remarks>A true result asks the caller to create the visual. A repeated call can return its existing handle without creating it.</remarks>
    public bool TryPredictSpawn(PredictionStream stream, ulong sequence, uint ordinal, out ulong handle)
    {
        handle = 0;
        if (State != ClientState.Active)
            return false;
        var origin = new PredictionOrigin(ActorId, stream, sequence, ordinal);
        var created = _outputs.TrySpawn(origin, CanStartOutput(origin), out handle);
        PublishOutputChanges();
        return created;
    }

    /// <summary>Get the visual handle of a predicted spawn paired to a currently visible actor.</summary>
    public bool TryGetPredictedSpawn(uint actorId, out ulong handle)
    {
        handle = 0;
        return State == ClientState.Active && _outputs.TryGetSpawn(actorId, out handle);
    }

    /// <summary>Return true once for a local effect predicted from a queued input.</summary>
    public bool TryPredictEffect(PredictionStream stream, ulong sequence, uint ordinal)
    {
        if (State != ClientState.Active)
            return false;
        var origin = new PredictionOrigin(ActorId, stream, sequence, ordinal);
        var created = _outputs.TryEffect(origin, CanStartOutput(origin));
        PublishOutputChanges();
        return created;
    }

    private bool CanStartOutput(PredictionOrigin origin) => !RollbackReplay.Active && HasPendingPredictionInput(origin);

    private bool HasPendingPredictionInput(PredictionOrigin origin)
    {
        switch (origin.Stream)
        {
            case PredictionStream.Action:
                foreach (var action in _pending)
                    if (action.Sequence == origin.Sequence)
                        return true;
                return false;
            case PredictionStream.Step:
                var pending = _stepInputs.Pending;
                return !pending.IsEmpty && origin.Sequence >= pending[0].Sequence && origin.Sequence <= pending[^1].Sequence;
            default:
                return false;
        }
    }

    private void PresentEffectsAfter(int delivered)
    {
        _outputs.ObserveEffects(_events.Delivered[delivered..]);
        PublishOutputChanges();
    }

    private void PublishOutputChanges()
    {
        if (_publishingOutputChanges)
            return;
        _publishingOutputChanges = true;
        try
        {
            while (_outputs.TryDequeue(out var change))
            {
                if (change.Handle == 0)
                    PredictedEffectChanged?.Invoke(new(change.Origin, change.Status));
                else
                    PredictedSpawnChanged?.Invoke(new(change.Handle, change.Origin, change.Status, change.ActorId));
            }
        }
        finally { _publishingOutputChanges = false; }
    }
}
