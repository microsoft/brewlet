namespace Brewlet.Tool;

/// <summary>An input the producer refuses before the brewlet CLI runs.</summary>
internal sealed class ProducerException(string message) : Exception(message);
