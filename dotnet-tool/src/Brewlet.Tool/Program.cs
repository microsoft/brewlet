using System.CommandLine;

namespace Brewlet.Tool;

/// <summary>
/// <c>dotnet brewlet build</c> and <c>dotnet brewlet push</c>: the .NET producer. It
/// knows how <c>dotnet publish</c> lays out an application and nothing else; every OCI
/// operation is the matching <c>brewlet</c> CLI's.
/// </summary>
internal static class Program
{
    public static int Main(string[] args) => Run(args, Console.Out, Console.Error);

    internal static int Run(string[] args, TextWriter output, TextWriter error)
    {
        var root = Commands.Create(error);
        var parse = root.Parse(args);
        if (parse.Errors.Count > 0)
        {
            foreach (var problem in parse.Errors)
            {
                error.WriteLine($"dotnet-brewlet: {problem.Message}");
            }

            error.WriteLine("Run 'dotnet brewlet --help' for usage.");
            return 2;
        }

        try
        {
            return parse.Invoke(new InvocationConfiguration { Output = output, Error = error, EnableDefaultExceptionHandler = false });
        }
        catch (ProducerException refused)
        {
            error.WriteLine($"dotnet-brewlet: {refused.Message}");
            return 1;
        }
        catch (Exception failure) when (failure is IOException or UnauthorizedAccessException)
        {
            // An unreadable file or a full disk is the user's to fix, not a crash.
            error.WriteLine($"dotnet-brewlet: {failure.Message}");
            return 1;
        }
    }
}
