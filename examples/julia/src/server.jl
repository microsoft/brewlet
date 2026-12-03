using Sockets
using Statistics

const samples = [18.0, 19.5, 21.0, 22.5, 24.0]
const body = """{"julia":"$(VERSION)","sample_size":$(length(samples)),"mean":$(mean(samples)),"sample_stddev":$(round(std(samples); digits=2))}\n"""
const response = "HTTP/1.1 200 OK\r\nContent-Type: application/json\r\n" *
                 "Content-Length: $(ncodeunits(body))\r\nConnection: close\r\n\r\n" * body

function serve(client)
    try
        for line in eachline(client)
            isempty(strip(line)) && break
        end
        write(client, response)
    catch error
        @warn "Request failed" exception=(error, catch_backtrace())
    finally
        close(client)
    end
end

server = listen(ip"0.0.0.0", 8080)
@info "Listening on port 8080"
while true
    let client = accept(server)
        @async serve(client)
    end
end
