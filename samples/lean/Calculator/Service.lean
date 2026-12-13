import Calculator.Store
import Calculator.Wire
import Leangage.Service

namespace Calculator.Service

open Calculator.Kernel Leangage.Service

def run (a : Principal) (s : Snapshot) (c : Command) : Decision (Option Memory) Reply :=
  decide transition Wire.respond a s c

def loadRun (a : Principal) (rows : Rows) (c : Command) :
    Option (Snapshot × Decision (Option Memory) Reply) :=
  fromRows Store.load run a rows c

end Calculator.Service
